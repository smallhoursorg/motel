// Package local is what the client reads from the machine it runs on,
// besides its environment: the programs it runs (ssh-keygen, ssh-add,
// git, and for signer add the box repository's own bin/secrets) and the
// box repository the working directory may be in. The client writes
// only what a command is asked to: the templates `motel template` is
// asked for (package template), and for signer add, in the box
// repository, its Caddyfiles, through bin/secrets its recipients files,
// and git's index and config. Never a token, a cache or a log.
package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Cmd is one program to run and wait for.
type Cmd struct {
	Name string
	Args []string
	// Dir is the working directory; empty is the client's own.
	Dir string
	// Stdin is the program's whole input.
	Stdin []byte
	// FD3, when not nil, is given to the program as its file
	// descriptor 3, which it can open as /dev/fd/3: a public key for
	// ssh-keygen when the agent holds the only copy of the key, with
	// no file written for it.
	FD3 []byte
	// NoTerminal runs the program so that it cannot reach a terminal:
	// in a session of its own, which has no controlling terminal, so
	// /dev/tty does not open; and with SSH_ASKPASS_REQUIRE=force and an
	// SSH_ASKPASS that fails, so OpenSSH asks no passphrase or PIN on
	// stdin either. A key that needs one then fails at once. The TUI
	// signs so, while its screen holds the terminal.
	NoTerminal bool
	// Stderr receives what the program writes there, as it writes it:
	// a hardware key's "touch your key" prompt must reach the person
	// while ssh-keygen waits. Nil discards it.
	Stderr io.Writer
}

// Runner runs programs. Exec is the real one; a test gives its own.
type Runner interface {
	// Output runs c and returns its stdout. A program that is not
	// installed is an error that matches exec.ErrNotFound; one that
	// exits non-zero, an *exec.ExitError.
	Output(ctx context.Context, c Cmd) ([]byte, error)
}

// waitDelay bounds the wait for a program's pipes after it ends.
const waitDelay = time.Second

// Exec runs programs with os/exec, in the client's own environment, so
// ssh-keygen and ssh-add reach the agent SSH_AUTH_SOCK names. That is
// the one way they have: unlike ssh, neither reads IdentityAgent from
// ~/.ssh/config (the README says so to the person).
type Exec struct{}

// Output runs c.
func (Exec) Output(ctx context.Context, c Cmd) ([]byte, error) {
	//nolint:gosec // G204: the program is one of the client's own three, or the box repository's bin/secrets for signer add; its arguments the client's
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	// Once the program has exited or the context has ended, its pipes
	// are waited on this long and no longer: a child it left behind
	// holding one cannot hang the client.
	cmd.WaitDelay = waitDelay
	cmd.Stdin = bytes.NewReader(c.Stdin)
	cmd.Stderr = c.Stderr
	if c.NoTerminal {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		// "false" fails whatever it is asked: no passphrase, no PIN. A
		// hardware key's touch needs no answer, and still works.
		askpass, err := exec.LookPath("false")
		if err != nil {
			askpass = "/usr/bin/false" //nolint:gosec // G101: a program's path, no credential
		}
		cmd.Env = append(os.Environ(), "SSH_ASKPASS="+askpass, "SSH_ASKPASS_REQUIRE=force")
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if c.FD3 != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		defer func() { _ = r.Close() }()
		// A public key line is far below a pipe's buffer, so it is
		// written whole before the program starts.
		_, err = w.Write(c.FD3)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		cmd.ExtraFiles = []*os.File{r}
	}
	err := cmd.Run()
	return out.Bytes(), err
}

// Repo is the box repository a directory is in: git's top level, the
// boxes at its top (a box is <host>/Caddyfile there, the layout
// examples/box sets up and bin/apply reads), and the box whose
// directory the given directory is inside, if any. NotBoxes are the
// directories at the top named as a box's, holding a regular
// Caddyfile, that are no box: git ignores them, or they are links. A
// refusal names them, so a person who meant one sees why it is not.
type Repo struct {
	Top      string
	Boxes    []string
	Here     string
	NotBoxes []string
}

// ignoreDeadline bounds the git that says which boxes it ignores: git
// opens every exclude file it reads, and one that is a FIFO (a
// .gitignore, or what core.excludesFile names) holds it for ever.
// Asked of 5,000 directories it answers in under 20 ms; the rest is
// for a cold or network file system. A hung git costs a command this
// long before it refuses.
var ignoreDeadline = 5 * time.Second

// BoxRepo finds the box repository dir is in. ok is false outside a
// git repository, when git is not installed, and in a repository with
// no box at its top, whose NotBoxes may still be set: only a box
// repository says which box a command means (which key, HoldsBoxes
// says). err is a repository whose boxes could not be read, which may
// be a box repository or not.
//
// A box is a directory at the top, not a link, named as a host with a
// dot, holding a regular Caddyfile (or a link to one), that git does
// not ignore. The working tree is read, and git is asked only which of
// those it ignores, by its exclude rules alone: it reads no index and
// no object, so nothing a repository holds, an unpacked archive's own
// .git among them, makes it fetch one, and so run a program the
// repository's config names.
func BoxRepo(ctx context.Context, run Runner, dir string) (repo Repo, ok bool, err error) {
	top, candidates, links, err := topDirs(ctx, run, dir)
	if err != nil || top == "" {
		return Repo{}, false, err
	}
	repo = Repo{Top: top, NotBoxes: links}
	ignored, err := ignoredOf(ctx, run, dir, top, candidates)
	if err != nil {
		return Repo{}, false, err
	}
	for _, name := range candidates {
		if ignored[name] {
			repo.NotBoxes = append(repo.NotBoxes, name)
		} else {
			// In ReadDir's order, by name, as a person reads a list of
			// hosts.
			repo.Boxes = append(repo.Boxes, name)
		}
	}
	slices.Sort(repo.NotBoxes)
	if len(repo.Boxes) == 0 {
		return Repo{Top: top, NotBoxes: repo.NotBoxes}, false, nil
	}
	// git names the top level by its real path; the directory may be
	// reached through a link.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	// The first element of dir's path under the top level: "." for the
	// top itself and ".." outside it, neither of which is a box's name.
	if rel, err := filepath.Rel(top, dir); err == nil {
		first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if slices.Contains(repo.Boxes, first) {
			repo.Here = first
		}
	}
	return repo, true, nil
}

// topDirs reads the top of the repository dir is in: its directories
// named as a box's that hold a regular Caddyfile, and its links to such
// directories, by name. top is "" outside a git repository and where
// git is not installed; err is a top that cannot be read.
func topDirs(ctx context.Context, run Runner, dir string) (top string, dirs, links []string, err error) {
	out, err := run.Output(ctx, Cmd{Name: "git", Args: []string{"rev-parse", "--show-toplevel"}, Dir: dir})
	if err != nil {
		return "", nil, nil, nil
	}
	top = strings.TrimSpace(string(out))
	if top == "" {
		return "", nil, nil, nil
	}
	entries, err := os.ReadDir(top)
	if err != nil {
		return "", nil, nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if !hostDir(name) || !regular(filepath.Join(top, name, "Caddyfile")) {
			continue
		}
		// What holds a Caddyfile and is no directory is a link to one:
		// passed over before git is asked, which refuses a path beyond
		// a link, the whole question with it.
		if e.IsDir() {
			dirs = append(dirs, name)
		} else {
			links = append(links, name)
		}
	}
	return top, dirs, links, nil
}

// HoldsBoxes says whether the top of the repository dir is in holds a
// directory named as a box's with a regular Caddyfile: a box, or one
// passed over as a box, because git ignores it or it is a link. git is
// not asked which, so its exclude rules decide nothing here. err is a
// top that cannot be read.
func HoldsBoxes(ctx context.Context, run Runner, dir string) (bool, error) {
	_, dirs, links, err := topDirs(ctx, run, dir)
	return len(dirs)+len(links) > 0, err
}

// ignoredOf asks git which of names, directories at top, it ignores,
// by each one's Caddyfile. --no-index: git reads only its exclude
// files, no index (whose sparse entries and skip-worktree files lead
// it to objects) and no object, and runs no core.fsmonitor. It is
// asked in dir, where rev-parse found the repository, of absolute
// paths, so a core.worktree elsewhere is answered by the same
// repository. git is not run when there is nothing to ask.
func ignoredOf(ctx context.Context, run Runner, dir, top string, names []string) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	asked := make(map[string]string, len(names))
	var in bytes.Buffer
	for _, name := range names {
		p := filepath.Join(top, name, "Caddyfile")
		asked[p] = name
		in.WriteString(p + "\x00")
	}
	dctx, cancel := context.WithTimeout(ctx, ignoreDeadline)
	defer cancel()
	var said bytes.Buffer
	out, err := run.Output(dctx, Cmd{Name: "git", Args: []string{"check-ignore", "-z", "--stdin", "--no-index"}, Dir: dir, Stdin: in.Bytes(), Stderr: &said})
	if err != nil && ctx.Err() == nil && errors.Is(dctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("git check-ignore did not say within %s which directories git ignores", ignoreDeadline)
	}
	// 0 is some ignored, each one's path ended by a NUL; 1 is none. Any
	// other end, a signal's among them, says nothing of which. An
	// *exec.ExitError, or a test Runner's.
	var exit interface{ ExitCode() int }
	none := errors.As(err, &exit) && exit.ExitCode() == 1
	if err != nil && !none {
		if words := strings.TrimSpace(said.String()); words != "" {
			return nil, fmt.Errorf("git check-ignore: %w: %s", err, strings.ReplaceAll(words, "\n", "; "))
		}
		return nil, fmt.Errorf("git check-ignore: %w", err)
	}
	if none && len(out) == 0 {
		return nil, nil
	}
	odd := errors.New("git check-ignore's answer is not the paths it was asked of")
	paths, ended := strings.CutSuffix(string(out), "\x00")
	if none || !ended {
		return nil, odd
	}
	ignored := map[string]bool{}
	for _, p := range strings.Split(paths, "\x00") {
		name, ok := asked[p]
		if !ok {
			return nil, odd
		}
		ignored[name] = true
	}
	return ignored, nil
}

// hostDir says whether a name at the top can be a box's: a box's main
// name has a dot; a directory without one (docs, packaging) is the
// repository's, not a box's, whatever it holds.
func hostDir(name string) bool { return IsHostname(name) && strings.Contains(name, ".") }

func regular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// boxPath is a box's Caddyfile as git lists it from the top.
var boxPath = regexp.MustCompile(`^[^/]+/Caddyfile$`)

// BoxFiles lists the boxes' Caddyfiles of the repository at top,
// relative to it: every <dir>/Caddyfile tracked or about to be, in byte
// order, as examples/box's bin/check and bin/install-moteld list them.
// So a directory git ignores holds no box, and one made and not yet
// committed does. A file tracked but deleted from the working tree is
// listed still, for the caller to pass over. Even with
// core.quotePath=false git quotes a name with a ", a \ or a control
// character in it, and a quoted name is none of these: no host's name
// has one. An error is git's failure, with what git said, wrapping the
// Runner's.
//
// core.fsmonitor is off: ls-files runs the program it names, and the
// repository's own config, which an unpacked archive can carry, may
// name any.
func BoxFiles(ctx context.Context, run Runner, top string) ([]string, error) {
	var said bytes.Buffer
	out, err := run.Output(ctx, Cmd{Name: "git", Args: []string{"-c", "core.fsmonitor=false", "-c", "core.quotePath=false", "ls-files", "--cached", "--others", "--exclude-standard"}, Dir: top, Stderr: &said})
	if err != nil {
		if words := strings.TrimSpace(said.String()); words != "" {
			return nil, fmt.Errorf("git ls-files: %w: %s", err, strings.ReplaceAll(words, "\n", "; "))
		}
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, f := range strings.Split(string(out), "\n") {
		if boxPath.MatchString(f) {
			files = append(files, f)
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

// AtTop says whether dir is the repository's top level.
func (r Repo) AtTop(dir string) bool {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Clean(dir) == filepath.Clean(r.Top)
}

// GitConfig reads one key of git's config as seen from dir: "" when it
// is unset or git cannot say.
func GitConfig(ctx context.Context, run Runner, dir, key string) string {
	out, err := run.Output(ctx, Cmd{Name: "git", Args: []string{"config", "--get", key}, Dir: dir})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// IsHostname is the box's name as box.BareHost reads a box_webhook
// address: dot-separated labels of letters, digits and inner hyphens,
// each at most 63 bytes, at most 253 in all; and lowercase, as the
// box's identity is.
func IsHostname(h string) bool {
	// Upper case is refused below, with every byte outside a-z, 0-9
	// and the hyphen.
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

// NotInstalled says whether err is a program that is not installed.
func NotInstalled(err error) bool { return errors.Is(err, exec.ErrNotFound) }
