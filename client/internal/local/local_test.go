package local

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestIsHostname(t *testing.T) {
	for _, h := range []string{"deploy.example.com", "a", "127.0.0.1", "x-1.example"} {
		if !IsHostname(h) {
			t.Errorf("%q refused", h)
		}
	}
	for _, h := range []string{"", "Deploy.example.com", "deploy.EXAMPLE.com", "deploy_example.com", "-a.example", "a-.example", "a..example", "a.example.", strings.Repeat("a", 64) + ".example", "deploy.example.com:443", "déploy.example"} {
		if IsHostname(h) {
			t.Errorf("%q taken", h)
		}
	}
}

// exitStatus is a program's exit, as an *exec.ExitError gives it.
type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// gitTop is git in a repository at top that ignores the directories of
// ignored: it answers rev-parse, and check-ignore as git does, exit
// status and all, noting in asked each check-ignore's directory,
// arguments and input. One that fails ends with failed, saying said.
type gitTop struct {
	top     string
	ignored []string
	failed  error
	said    string
	asked   *[]string
}

func (g gitTop) Output(_ context.Context, c Cmd) ([]byte, error) {
	if c.Name != "git" {
		return nil, exec.ErrNotFound
	}
	switch c.Args[0] {
	case "rev-parse":
		return []byte(g.top + "\n"), nil
	case "check-ignore":
	default:
		return nil, exitStatus(129)
	}
	if g.asked != nil {
		*g.asked = append(*g.asked, c.Dir+": "+strings.Join(c.Args, " ")+" < "+strings.ReplaceAll(string(c.Stdin), "\x00", "|"))
	}
	if g.failed != nil {
		if c.Stderr != nil {
			_, _ = io.WriteString(c.Stderr, g.said)
		}
		return nil, g.failed
	}
	var out []byte
	for _, p := range strings.Split(strings.TrimSuffix(string(c.Stdin), "\x00"), "\x00") {
		if rel, err := filepath.Rel(g.top, p); err == nil && slices.Contains(g.ignored, filepath.Dir(rel)) {
			out = append(out, p+"\x00"...)
		}
	}
	if len(out) == 0 {
		return nil, exitStatus(1)
	}
	return out, nil
}

// gitSays is git in a repository at its top whose check-ignore prints
// out and ends with err, whatever it is asked.
type gitSays struct {
	top, out string
	err      error
}

func (g gitSays) Output(_ context.Context, c Cmd) ([]byte, error) {
	if c.Args[0] == "rev-parse" {
		return []byte(g.top + "\n"), nil
	}
	return []byte(g.out), g.err
}

// files writes an empty file at each path under top.
func files(t *testing.T, top string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(top, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func realTemp(t *testing.T) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return top
}

// A directory named without a dot is the repository's own, never a
// box, whatever it holds.
func TestBoxRepoNeedsADot(t *testing.T) {
	top := realTemp(t)
	files(t, top, "docs/Caddyfile", "packaging/Caddyfile")
	if repo, ok, err := BoxRepo(context.Background(), gitTop{top: top}, top); ok || err != nil || repo.NotBoxes != nil {
		t.Fatalf("a repository whose only Caddyfiles are in docs/ and packaging/ is a box repository: %+v, %v", repo, err)
	}
	files(t, top, "deploy.example.com/Caddyfile")
	repo, ok, err := BoxRepo(context.Background(), gitTop{top: top}, filepath.Join(top, "docs"))
	if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"deploy.example.com"}) || repo.Here != "" {
		t.Fatalf("BoxRepo = %+v, %v, %v; want the one dotted box, and docs not a box", repo, ok, err)
	}
}

// A directory git ignores is no box, though it holds a Caddyfile, and
// the refusals name it; every other one is, tracked or not.
func TestBoxRepoIgnored(t *testing.T) {
	top := realTemp(t)
	files(t, top, "a.example.com/Caddyfile", "b.example.com/Caddyfile", "old.example.com/Caddyfile", "old.example.com/apps/x")
	g := gitTop{top: top, ignored: []string{"old.example.com"}}
	for dir, here := range map[string]string{
		top:                                 "",
		filepath.Join(top, "a.example.com"): "a.example.com",
		filepath.Join(top, "old.example.com", "apps"): "",
	} {
		repo, ok, err := BoxRepo(context.Background(), g, dir)
		if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com", "b.example.com"}) || repo.Here != here || !slices.Equal(repo.NotBoxes, []string{"old.example.com"}) {
			t.Errorf("from %s: %+v, %v, %v; want the two boxes, not the ignored one, which is named, here %q", dir, repo, ok, err, here)
		}
	}
	// A repository whose every box git ignores is no box repository, and
	// says which it passed over.
	g.ignored = []string{"a.example.com", "b.example.com", "old.example.com"}
	if repo, ok, err := BoxRepo(context.Background(), g, top); ok || err != nil || !slices.Equal(repo.NotBoxes, g.ignored) {
		t.Errorf("an ignored box makes a box repository, or is not said: %+v, %v", repo, err)
	}
}

// A Caddyfile the working tree does not have is no box, tracked or
// not, and the shell inside what is left of its directory is in no
// box.
func TestBoxRepoDeletedHere(t *testing.T) {
	top := realTemp(t)
	files(t, top, "a.example.com/Caddyfile", "gone.example.com/apps/x")
	repo, ok, err := BoxRepo(context.Background(), gitTop{top: top}, filepath.Join(top, "gone.example.com", "apps"))
	if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com"}) || repo.Here != "" || repo.NotBoxes != nil {
		t.Fatalf("BoxRepo = %+v, %v, %v; want a.example.com alone, and no box here", repo, ok, err)
	}
}

// A repository git finds and cannot say which boxes it ignores is said,
// with git's words: it may be a box repository, so it is neither one
// nor not one. Only an exit of 0 with the paths asked of, each ended
// by a NUL, or of 1 with nothing, is an answer.
func TestBoxRepoGitFails(t *testing.T) {
	top := realTemp(t)
	files(t, top, "a.example.com/Caddyfile")
	asked := filepath.Join(top, "a.example.com", "Caddyfile")
	for _, c := range []struct {
		name string
		run  Runner
		want string
	}{
		{"exit 128", gitTop{top: top, failed: exitStatus(128), said: "error: bad signature\nfatal: index file corrupt\n"}, "git check-ignore: exit status 128: error: bad signature; fatal: index file corrupt"},
		{"exit 2", gitTop{top: top, failed: exitStatus(2)}, "git check-ignore: exit status 2"},
		{"a signal", gitTop{top: top, failed: exitStatus(-1)}, "git check-ignore: exit status -1"},
		{"no exit status", gitTop{top: top, failed: errors.New("fork/exec: resource temporarily unavailable")}, "git check-ignore: fork/exec: resource temporarily unavailable"},
		{"0 and nothing", gitSays{top: top}, "git check-ignore's answer is not the paths it was asked of"},
		{"1 and a path", gitSays{top: top, out: asked + "\x00", err: exitStatus(1)}, "git check-ignore's answer is not the paths it was asked of"},
		{"a path not asked of", gitSays{top: top, out: asked + "\x00" + filepath.Join(top, "b.example.com", "Caddyfile") + "\x00"}, "git check-ignore's answer is not the paths it was asked of"},
		{"a path not ended", gitSays{top: top, out: asked}, "git check-ignore's answer is not the paths it was asked of"},
	} {
		repo, ok, err := BoxRepo(context.Background(), c.run, top)
		if ok || err == nil || err.Error() != c.want {
			t.Errorf("%s: BoxRepo = %+v, %v, %v; want %q", c.name, repo, ok, err, c.want)
		}
	}
	if repo, ok, err := BoxRepo(context.Background(), gitSays{top: top, out: asked + "\x00"}, top); ok || err != nil || !slices.Equal(repo.NotBoxes, []string{"a.example.com"}) {
		t.Errorf("0 and the path asked of: %+v, %v, %v; want it ignored", repo, ok, err)
	}
	// A top level that cannot be read is said too.
	if repo, ok, err := BoxRepo(context.Background(), gitTop{top: filepath.Join(top, "gone")}, top); ok || err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("BoxRepo = %+v, %v, %v; want the top's error", repo, ok, err)
	}
}

// git is asked once, in the directory rev-parse was asked in, of each
// dotted directory's Caddyfile at the top by its full path, and of
// nothing else: not of a directory with no Caddyfile, nor of a link,
// whose path git would refuse. With no such directory it is not asked
// at all.
func TestBoxRepoAsksOfTheCandidates(t *testing.T) {
	top := realTemp(t)
	var asked []string
	g := gitTop{top: top, asked: &asked}
	files(t, top, "a.example.com/Caddyfile", "a.example.com/apps/x", "b.example.com/Caddyfile", "docs/Caddyfile", "empty.example.com/apps/x", "notes.example.com.txt")
	if err := os.Symlink("b.example.com", filepath.Join(top, "c.example.com")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(top, "a.example.com", "apps")
	repo, ok, err := BoxRepo(context.Background(), g, dir)
	if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com", "b.example.com"}) || !slices.Equal(repo.NotBoxes, []string{"c.example.com"}) {
		t.Fatalf("BoxRepo: %+v, %v, %v; want a and b, and the link c named", repo, ok, err)
	}
	want := dir + ": check-ignore -z --stdin --no-index < " + filepath.Join(top, "a.example.com", "Caddyfile") + "|" + filepath.Join(top, "b.example.com", "Caddyfile") + "|"
	if !slices.Equal(asked, []string{want}) {
		t.Errorf("git asked %q, want %q", asked, want)
	}
	asked = nil
	for _, d := range []string{"a.example.com", "b.example.com"} {
		if err := os.RemoveAll(filepath.Join(top, d)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := BoxRepo(context.Background(), g, top); ok || err != nil || asked != nil {
		t.Errorf("no dotted directory with a Caddyfile: %v, %v, git asked %q", ok, err, asked)
	}
}

// Boxes come by name: a.example.com before a.example.com.au.
func TestBoxRepoByName(t *testing.T) {
	top := realTemp(t)
	files(t, top, "a.example.com.au/Caddyfile", "a.example.com/Caddyfile")
	repo, ok, err := BoxRepo(context.Background(), gitTop{top: top}, top)
	if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com", "a.example.com.au"}) {
		t.Fatalf("BoxRepo = %+v, %v, %v", repo, ok, err)
	}
}

// A program that leaves a child holding its stdout cannot hang the
// client past waitDelay.
func TestExecDoesNotWaitForAChildLeftBehind(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("SKIPPED — NOT TESTED HERE: no sh to start a program that leaves a child behind")
	}
	start := time.Now()
	out, err := Exec{}.Output(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "sleep 5 & echo done"}})
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("Output took %s: it waited for the child", took)
	}
	if string(out) != "done\n" || (err != nil && !errors.Is(err, exec.ErrWaitDelay)) {
		t.Fatalf("out %q, err %v", out, err)
	}
}

// FD3 reaches the program as its descriptor 3.
func TestExecFD3(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("SKIPPED — NOT TESTED HERE: no sh")
	}
	out, err := Exec{}.Output(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "cat <&3; cat"}, Stdin: []byte("in\n"), FD3: []byte("three\n")})
	if err != nil || string(out) != "three\nin\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
}

// A box is a regular Caddyfile in a dotted directory, and the shell's
// directory names it only from inside that directory.
func TestBoxRepoHere(t *testing.T) {
	top := realTemp(t)
	if err := os.MkdirAll(filepath.Join(top, "dir.example.com", "Caddyfile"), 0o755); err != nil {
		t.Fatal(err)
	}
	files(t, top, "a.example.com/Caddyfile", "a.example.com/apps/x")
	outside := realTemp(t)
	for dir, here := range map[string]string{
		filepath.Join(top, "a.example.com", "apps"): "a.example.com",
		filepath.Join(top, "a.example.com"):         "a.example.com",
		top:                                         "",
		filepath.Join(top, "dir.example.com"):       "",
		outside:                                     "",
	} {
		repo, ok, err := BoxRepo(context.Background(), gitTop{top: top}, dir)
		if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com"}) || repo.Here != here {
			t.Errorf("from %s: %+v, %v, %v; want the one box, here %q (a Caddyfile that is a directory is no box)", dir, repo, ok, err, here)
		}
	}
}

// TestNoTerminal: a program run with NoTerminal leads a session of its
// own, which has no controlling terminal, and finds OpenSSH told to ask
// only a program that fails (SSH_ASKPASS_REQUIRE=force).
func TestNoTerminal(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("NOT RUN: no /proc to read a session from")
	}
	out, err := Exec{}.Output(context.Background(), Cmd{Name: "sh", NoTerminal: true,
		Args: []string{"-c", `printf '%s|%s|' "$SSH_ASKPASS_REQUIRE" "$SSH_ASKPASS"; read -r line < /proc/$$/stat; echo "$line"`}})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(out), "|", 3)
	if len(parts) != 3 || parts[0] != "force" || filepath.Base(parts[1]) != "false" {
		t.Fatalf("the program sees %q", out)
	}
	// /proc/<pid>/stat: pid (comm) state ppid pgrp session …
	f := strings.Fields(parts[2][strings.LastIndexByte(parts[2], ')')+1:])
	pid := strings.Fields(parts[2])[0]
	if len(f) < 4 || f[3] != pid {
		t.Errorf("the program is not the leader of its own session: pid %s, session %v", pid, f)
	}
}

// hermeticGit is the environment for a test that runs git itself: no
// GIT_* variable from the test's own, no system config, and a home with
// no config or ignore file (GIT_CONFIG_GLOBAL alone would still leave
// ~/.config/git/ignore read). It skips where git or sh is not
// installed.
func hermeticGit(t *testing.T) {
	t.Helper()
	for _, p := range []string{"git", "sh"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("SKIPPED — NOT TESTED HERE: no " + p)
		}
	}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
	home := realTemp(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// gitIn runs git in dir and returns what it prints, trimmed.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// newRepo is a git repository in a directory of its own, holding the
// files given, each an empty file.
func newRepo(t *testing.T, paths ...string) string {
	t.Helper()
	top := realTemp(t)
	gitIn(t, top, "init", "-q")
	files(t, top, paths...)
	return top
}

// dropObject deletes a loose object, by the id git gives for rev.
func dropObject(t *testing.T, top, rev string) {
	t.Helper()
	id := gitIn(t, top, "rev-parse", rev)
	if err := os.Remove(filepath.Join(top, ".git", "objects", id[:2], id[2:])); err != nil {
		t.Fatal(err)
	}
}

// planted is a program that notes each run in a file; ran says how
// many times it has run.
func planted(t *testing.T) (path string, ran func() int) {
	t.Helper()
	dir := realTemp(t)
	path, log := filepath.Join(dir, "planted"), filepath.Join(dir, "ran")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho ran >> '"+log+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "ran\n")
	}
}

// TestBoxRepoRunsNoProgram: a repository's own config can name
// programs git runs, and an unpacked archive can carry its .git. The
// lookup runs none, where git's own listing runs each: an index whose
// sparse directory's tree is missing, or a .gitignore tracked,
// skip-worktree, absent and its blob missing, in a partial clone,
// makes ls-files fetch the object through the transport the config
// names (upload-pack, core.sshCommand, an ext:: URL); and ls-files runs
// core.fsmonitor.
func TestBoxRepoRunsNoProgram(t *testing.T) {
	hermeticGit(t)
	promisor := func(top, url string) {
		gitIn(t, top, "config", "extensions.partialClone", "origin")
		gitIn(t, top, "config", "remote.origin.promisor", "true")
		gitIn(t, top, "config", "remote.origin.partialclonefilter", "blob:none")
		gitIn(t, top, "config", "remote.origin.url", url)
	}
	sparse := func(t *testing.T) string {
		top := newRepo(t, "a.example.com/Caddyfile", "big/f")
		gitIn(t, top, "add", ".")
		gitIn(t, top, "commit", "-qm", "x")
		gitIn(t, top, "sparse-checkout", "init", "--cone", "--sparse-index")
		gitIn(t, top, "sparse-checkout", "set", "a.example.com")
		dropObject(t, top, "HEAD:big")
		files(t, top, "b.example.com/Caddyfile")
		return top
	}
	for _, c := range []struct {
		name  string
		build func(t *testing.T, program string) string
	}{
		{"a sparse directory's missing tree, by upload-pack", func(t *testing.T, program string) string {
			top := sparse(t)
			promisor(top, filepath.Join(top, "nowhere"))
			gitIn(t, top, "config", "remote.origin.uploadpack", program)
			return top
		}},
		{"a sparse directory's missing tree, by core.sshCommand", func(t *testing.T, program string) string {
			top := sparse(t)
			promisor(top, "ssh://example.invalid/x")
			gitIn(t, top, "config", "core.sshCommand", program)
			return top
		}},
		{"a sparse directory's missing tree, by an ext:: URL", func(t *testing.T, program string) string {
			top := sparse(t)
			promisor(top, "ext::"+program+" %S")
			gitIn(t, top, "config", "protocol.ext.allow", "always")
			return top
		}},
		{"a skip-worktree .gitignore's missing blob", func(t *testing.T, program string) string {
			top := newRepo(t, "a.example.com/Caddyfile")
			if err := os.WriteFile(filepath.Join(top, ".gitignore"), []byte("old.example.com/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, top, "add", ".")
			gitIn(t, top, "commit", "-qm", "x")
			gitIn(t, top, "update-index", "--skip-worktree", ".gitignore")
			dropObject(t, top, "HEAD:.gitignore")
			if err := os.Remove(filepath.Join(top, ".gitignore")); err != nil {
				t.Fatal(err)
			}
			files(t, top, "b.example.com/Caddyfile")
			promisor(top, filepath.Join(top, "nowhere"))
			gitIn(t, top, "config", "remote.origin.uploadpack", program)
			return top
		}},
		{"core.fsmonitor", func(t *testing.T, program string) string {
			top := newRepo(t, "a.example.com/Caddyfile", "b.example.com/Caddyfile")
			gitIn(t, top, "add", ".")
			gitIn(t, top, "commit", "-qm", "x")
			gitIn(t, top, "config", "core.fsmonitor", program)
			return top
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			program, ran := planted(t)
			top := c.build(t, program)
			repo, ok, err := BoxRepo(context.Background(), Exec{}, top)
			if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com", "b.example.com"}) {
				t.Errorf("BoxRepo = %+v, %v, %v; want both boxes, git asked of them", repo, ok, err)
			}
			if n := ran(); n != 0 {
				t.Errorf("the repository's program ran %d times", n)
			}
			// The control: git asked as the lookup once asked it runs the
			// program, so the test is one that could fail.
			cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard")
			cmd.Dir = top
			_ = cmd.Run()
			if ran() == 0 {
				t.Error("the control: git ls-files ran no program, so this repository tests nothing")
			}
		})
	}
}

// TestBoxRepoRealGit is BoxRepo against git itself, whose answers the
// fakes above model: what it ignores, by each of its exclude files and
// over what it tracks; and what is a box though git tracks it as
// something else, or not at all.
func TestBoxRepoRealGit(t *testing.T) {
	hermeticGit(t)
	top := newRepo(t, "trk.example.com/Caddyfile", "trk.example.com/apps/x", "trkign.example.com/Caddyfile", "gone.example.com/Caddyfile", "gone.example.com/apps/x")
	gitIn(t, top, "add", ".")
	gitIn(t, top, "commit", "-qm", "x")
	files(t, top, "untr.example.com/Caddyfile", "gi.example.com/Caddyfile", "ex.example.com/Caddyfile", "xf.example.com/Caddyfile", "docs/Caddyfile", "target")
	if err := os.WriteFile(filepath.Join(top, ".gitignore"), []byte("gi.example.com/\ntrkign.example.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(top, ".git", "info", "exclude"), []byte("ex.example.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	excludes := filepath.Join(realTemp(t), "excludes")
	if err := os.WriteFile(excludes, []byte("xf.example.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, top, "config", "core.excludesFile", excludes)
	if err := os.Remove(filepath.Join(top, "gone.example.com", "Caddyfile")); err != nil {
		t.Fatal(err)
	}
	// A link to a directory with a Caddyfile, outside the repository.
	elsewhere := realTemp(t)
	files(t, elsewhere, "Caddyfile")
	if err := os.Symlink(elsewhere, filepath.Join(top, "lnk.example.com")); err != nil {
		t.Fatal(err)
	}
	// A repository of its own inside this one, and a submodule.
	gitIn(t, newRepoAt(t, top, "nest.example.com"), "status", "-s")
	sub := newRepoAt(t, top, "sub.example.com")
	gitIn(t, sub, "add", ".")
	gitIn(t, sub, "commit", "-qm", "x")
	gitIn(t, top, "add", "sub.example.com")
	// A Caddyfile that is a directory, a link to a file, and a link to
	// nothing.
	if err := os.MkdirAll(filepath.Join(top, "cdir.example.com", "Caddyfile"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"clink.example.com": "../target", "cnone.example.com": "../none"} {
		if err := os.Mkdir(filepath.Join(top, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, filepath.Join(top, name, "Caddyfile")); err != nil {
			t.Fatal(err)
		}
	}

	repo, ok, err := BoxRepo(context.Background(), Exec{}, filepath.Join(top, "trk.example.com", "apps"))
	if !ok || err != nil ||
		!slices.Equal(repo.Boxes, []string{"clink.example.com", "nest.example.com", "sub.example.com", "trk.example.com", "untr.example.com"}) ||
		!slices.Equal(repo.NotBoxes, []string{"ex.example.com", "gi.example.com", "lnk.example.com", "trkign.example.com", "xf.example.com"}) ||
		repo.Here != "trk.example.com" || repo.Top != top {
		t.Errorf("BoxRepo = %+v, %v, %v; want the untracked, tracked, linked-Caddyfile, nested and submodule boxes; the ignored ones and the link named; here trk.example.com", repo, ok, err)
	}

	// core.worktree elsewhere: the top is that directory, as git says,
	// and git answers for it from the repository's own directory.
	work := realTemp(t)
	files(t, work, "a.example.com/Caddyfile", "old.example.com/Caddyfile")
	if err := os.WriteFile(filepath.Join(work, ".gitignore"), []byte("old.example.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, top, "config", "core.worktree", work)
	repo, ok, err = BoxRepo(context.Background(), Exec{}, top)
	if !ok || err != nil || repo.Top != work || !slices.Equal(repo.Boxes, []string{"a.example.com"}) || !slices.Equal(repo.NotBoxes, []string{"old.example.com"}) || repo.Here != "" {
		t.Errorf("core.worktree elsewhere: %+v, %v, %v; want its box, its ignored one named, and no box here", repo, ok, err)
	}
}

// newRepoAt is a git repository at dir under top, holding a Caddyfile.
func newRepoAt(t *testing.T, top, dir string) string {
	t.Helper()
	files(t, top, dir+"/Caddyfile")
	gitIn(t, filepath.Join(top, dir), "init", "-q")
	return filepath.Join(top, dir)
}

// TestBoxRepoDeadline: git hangs opening a .gitignore that is a FIFO,
// and the lookup stops at its deadline, saying so; an interrupt before
// then is the interrupt, not the deadline.
func TestBoxRepoDeadline(t *testing.T) {
	hermeticGit(t)
	top := newRepo(t, "a.example.com/Caddyfile")
	if err := syscall.Mkfifo(filepath.Join(top, ".gitignore"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { ignoreDeadline = d }(ignoreDeadline)
	ignoreDeadline = 200 * time.Millisecond
	start := time.Now()
	repo, ok, err := BoxRepo(context.Background(), Exec{}, top)
	if ok || err == nil || err.Error() != "git check-ignore did not say within 200ms which directories git ignores" {
		t.Errorf("BoxRepo = %+v, %v, %v; want the deadline named", repo, ok, err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("BoxRepo took %s", took)
	}
	ignoreDeadline = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := BoxRepo(ctx, Exec{}, top); err == nil || strings.Contains(err.Error(), "did not say within") || ctx.Err() == nil {
		t.Errorf("an interrupt: %v; want git's end, not the deadline", err)
	}
}

// TestBoxFilesRealGit is signer add's listing against git itself:
// every <dir>/Caddyfile tracked or about to be, an unmerged one once,
// in byte order, names as they are; not one git ignores, nor one
// behind a link or in another repository; and the repository's own
// core.fsmonitor program is not run.
func TestBoxFilesRealGit(t *testing.T) {
	hermeticGit(t)
	top := newRepo(t, "tracked.example.com/Caddyfile", "gone.example.com/Caddyfile", "A.example.com/Caddyfile")
	gitIn(t, top, "add", ".")
	if err := os.Remove(filepath.Join(top, "gone.example.com", "Caddyfile")); err != nil {
		t.Fatal(err)
	}
	files(t, top, "conflict.example.com/Caddyfile")
	blob := gitIn(t, top, "hash-object", "-w", "conflict.example.com/Caddyfile")
	cmd := exec.Command("git", "update-index", "--index-info")
	cmd.Dir = top
	cmd.Stdin = strings.NewReader("100644 " + blob + " 1\tconflict.example.com/Caddyfile\n100644 " + blob + " 2\tconflict.example.com/Caddyfile\n100644 " + blob + " 3\tconflict.example.com/Caddyfile\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-index: %v: %s", err, out)
	}
	files(t, top, "new.example.com/Caddyfile", "old.example.com/Caddyfile", "é.example/Caddyfile")
	if err := os.WriteFile(filepath.Join(top, ".gitignore"), []byte("old.example.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	newRepoAt(t, top, "nested.example.com")
	if err := os.Symlink("tracked.example.com", filepath.Join(top, "link.example.com")); err != nil {
		t.Fatal(err)
	}
	program, ran := planted(t)
	gitIn(t, top, "config", "core.fsmonitor", program)
	all, err := BoxFiles(context.Background(), Exec{}, top)
	want := []string{"A.example.com/Caddyfile", "conflict.example.com/Caddyfile", "gone.example.com/Caddyfile", "new.example.com/Caddyfile", "tracked.example.com/Caddyfile", "é.example/Caddyfile"}
	if err != nil || !slices.Equal(all, want) {
		t.Errorf("BoxFiles = %q, %v; want %q", all, err, want)
	}
	if n := ran(); n != 0 {
		t.Errorf("the repository's core.fsmonitor program ran %d times", n)
	}
}
