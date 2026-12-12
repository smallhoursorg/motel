package boxhealth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/smallhoursorg/motel/liveswap/wire"
)

func ok(says string) result { return result{state: wire.HealthOK, says: says} }

func look(says, do string) result { return result{state: wire.HealthLook, says: says, do: do} }

// couldNotTell is a read that failed: said in the row, and in moteld's
// journal with the error.
func (h *host) couldNotTell(row, says string, err error) result {
	h.log().Warn("box health: could not tell", zap.String("row", row), zap.String("says", says), zap.Error(err))
	if err != nil {
		says += ": " + clip(err.Error())
	}
	return result{state: wire.HealthCouldNotTell, says: says, do: journalDo}
}

// countOf is n things, naming up to five.
func countOf(names []string, thing string) string {
	s := strconv.Itoa(len(names)) + " " + thing
	if len(names) != 1 {
		s += "s"
	}
	shown := names
	if len(shown) > 5 {
		shown = shown[:5]
	}
	s += " (" + strings.Join(shown, ", ")
	if len(names) > len(shown) {
		s += fmt.Sprintf(" and %d more", len(names)-len(shown))
	}
	return s + ")"
}

// packageStatus is dpkg's status of a package, as db:Status-Abbrev
// ("ii " installed) and its version.
func (h *host) packageStatus(ctx context.Context, pkg string) (string, error) {
	out, err := h.run(ctx, 10*time.Second, dpkgQuery, "-W", "-f=${db:Status-Abbrev} ${Version}", pkg)
	return string(out), err
}

func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }

// kernelParts splits a kernel release into its version, every number
// before its flavour, and the flavour, the trailing words that are not
// all digits, which a newer kernel of the same kind shares:
// 6.12.118+deb13-cloud-arm64 is [6 12 118 13] and cloud-arm64,
// 6.8.0-45-generic-64k is [6 8 0 45] and generic-64k.
func kernelParts(release string) ([]int, string, bool) {
	words := strings.Split(release, "-")
	i := len(words)
	for i > 1 && strings.Trim(words[i-1], "0123456789") != "" {
		i--
	}
	head := strings.Join(words[:i], "-")
	nums := number.FindAllString(head, -1)
	if len(nums) < 3 || !strings.HasPrefix(head, nums[0]+".") {
		return nil, "", false
	}
	v := make([]int, len(nums))
	for j, n := range nums {
		v[j], _ = strconv.Atoi(n)
	}
	return v, strings.Join(words[i:], "-"), true
}

var number = regexp.MustCompile(`\d+`)

// token is a word another program wrote that a row may carry as it is.
var token = regexp.MustCompile(`^[a-z][a-z-]{0,15}$`)

// reboot is the reboot row: whether a reboot waits, since when and for
// what, and a shutdown already scheduled. unattended-upgrades' kernel
// hook writes /run/reboot-required; a kernel newer than the running one
// is also read from /lib/modules, which a kernel installed by hand
// leaves too.
func (h *host) reboot() result {
	const row = wire.HealthReboot
	var why []string
	var since time.Time
	note := func(t time.Time) {
		if since.IsZero() || t.Before(since) {
			since = t
		}
	}
	fi, err := h.stat("/run/reboot-required")
	switch {
	case err == nil:
		note(fi.ModTime())
		if b, err := h.readFile("/run/reboot-required.pkgs"); err == nil {
			var pkgs []string
			for _, p := range strings.Fields(string(b)) {
				if !slices.Contains(pkgs, p) {
					pkgs = append(pkgs, p)
				}
			}
			if len(pkgs) > 0 {
				why = append(why, "for "+countOf(pkgs, "package"))
			}
		}
		if len(why) == 0 {
			why = append(why, "/run/reboot-required is there")
		}
	case !isNotExist(err):
		return h.couldNotTell(row, "could not read /run/reboot-required", err)
	}

	running, err := h.kernel()
	if err != nil {
		return h.couldNotTell(row, "could not read the running kernel", err)
	}
	newest, at, err := h.newestKernel(running)
	if err != nil {
		return h.couldNotTell(row, "could not compare the running kernel with /lib/modules", err)
	}
	if newest != "" {
		note(at)
		why = append(why, "kernel "+newest+" is installed, "+running+" runs")
	}

	scheduled, err := h.scheduledShutdown()
	if err != nil {
		return h.couldNotTell(row, "could not read /run/systemd/shutdown/scheduled", err)
	}
	if len(why) == 0 {
		return ok("none waits; kernel " + running + " runs" + scheduled)
	}
	return look("a reboot waits since "+stamp(since)+": "+strings.Join(why, "; ")+scheduled, doReboot)
}

const doReboot = "on the box, as root: systemctl reboot"

// scheduledShutdown is "; a <mode> is scheduled for <time>" when
// systemd holds one (shutdown -r <time>), and "" when none.
func (h *host) scheduledShutdown() (string, error) {
	b, err := h.readFile("/run/systemd/shutdown/scheduled")
	if isNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var when time.Time
	mode := "shutdown"
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "USEC="); ok {
			if us, err := strconv.ParseInt(v, 10, 64); err == nil {
				when = time.UnixMicro(us)
			}
		}
		if v, ok := strings.CutPrefix(line, "MODE="); ok && token.MatchString(v) {
			mode = v
		}
	}
	if when.IsZero() {
		return "", nil
	}
	return "; a " + mode + " is scheduled for " + stamp(when), nil
}

// newestKernel is the newest kernel of the running one's flavour in
// /lib/modules when it is newer than the running one, and when it came.
// A kernel counts when its modules.dep is there: a kernel package's
// removal deletes it, and may leave the directory.
func (h *host) newestKernel(running string) (string, time.Time, error) {
	bestV, flavour, ok := kernelParts(running)
	if !ok {
		return "", time.Time{}, fmt.Errorf("kernel %s: no version to compare", running)
	}
	entries, err := fs.ReadDir(h.root, "lib/modules")
	if isNotExist(err) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	best := ""
	var at time.Time
	for _, e := range entries {
		v, f, ok := kernelParts(e.Name())
		if !ok || f != flavour || slices.Compare(v, bestV) <= 0 {
			continue
		}
		if fi, err := fs.Stat(h.root, "lib/modules/"+e.Name()+"/modules.dep"); err == nil {
			best, bestV, at = e.Name(), v, fi.ModTime()
		}
	}
	return best, at, nil
}

// moteldRelease is the moteld release row: the one running against the
// one installed.
func (h *host) moteldRelease(ctx context.Context) result {
	const row = wire.HealthMoteldRelease
	running := strings.TrimPrefix(h.release, "v")
	out, err := h.packageStatus(ctx, "moteld")
	if err != nil {
		return h.couldNotTell(row, "running "+running+"; could not read the installed package", err)
	}
	st, installed, _ := strings.Cut(out, " ")
	installed = strings.TrimSpace(installed)
	// The abbreviation is the wanted state, the state and an error flag:
	// a hold ("hi") is installed, and "iiR" needs reinstalling.
	if len(st) != 2 || st[1] != 'i' {
		return look("running "+running+"; dpkg says the package is "+strconv.Quote(strings.TrimSpace(st)), "on the box, as root: dpkg --audit")
	}
	// The package spells a pre-release with a tilde, which dpkg sorts
	// before the release (packaging/nfpm.yaml); moteld with a hyphen.
	if strings.Replace(installed, "~", "-", 1) != running {
		return look("running "+running+"; installed "+installed, "on the box, as root: systemctl restart moteld")
	}
	return ok("running " + running + "; installed " + installed)
}

// clock is the clock row.
func (h *host) clock() result {
	synced, err := h.synced()
	if err != nil {
		return h.couldNotTell(wire.HealthClock, "could not ask the kernel", err)
	}
	if !synced {
		return look("not synchronised, the kernel says", "on the box: timedatectl timesync-status")
	}
	return ok("synchronised, the kernel says")
}

// failedUnits is the failed units row: the system manager's, and the
// apps' manager's.
func (h *host) failedUnits(ctx context.Context) result {
	const row = wire.HealthFailedUnits
	var system []string
	sys, err := h.systemd(ctx)
	if err == nil {
		system, err = sys.failed(ctx)
		sys.close()
	}
	apps, appsErr := h.appsFailed(ctx)
	switch {
	case len(system) > 0 || len(apps) > 0:
		var parts []string
		do := "on the box: systemctl --failed"
		if len(system) > 0 {
			slices.Sort(system)
			parts = append(parts, "the system's "+countOf(system, "unit"))
		} else {
			do = "on the box, as root: systemctl --user -M motel@ --failed"
		}
		if len(apps) > 0 {
			parts = append(parts, "the apps' "+countOf(apps, "unit"))
		}
		if err != nil {
			parts = append(parts, "the system's could not be read")
		}
		if appsErr != nil {
			parts = append(parts, "the apps' could not be read")
		}
		return look("failed: "+strings.Join(parts, "; "), do)
	case err != nil:
		return h.couldNotTell(row, "could not read the system's failed units", err)
	case appsErr != nil:
		return h.couldNotTell(row, "could not read the apps' failed units", appsErr)
	}
	return ok("none, of the system's or the apps'")
}
