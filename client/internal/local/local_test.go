package local

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

// gitTop is git in a repository at top, which tracks the files of
// tracked and has untracked and ignored ones besides: it answers
// rev-parse, and ls-files as git does for the flags and paths it is
// given, noting its whole command in asked. A listing that fails ends with
// failed, saying said.
type gitTop struct {
	top                         string
	tracked, untracked, ignored []string
	failed                      error
	said                        string
	asked                       *[]string
}

func (g gitTop) Output(_ context.Context, c Cmd) ([]byte, error) {
	if c.Name != "git" {
		return nil, exec.ErrNotFound
	}
	args := c.Args
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	if args[0] == "rev-parse" {
		return []byte(g.top + "\n"), nil
	}
	if args[0] != "ls-files" {
		return nil, errors.New("exit status 1")
	}
	if g.asked != nil {
		*g.asked = append(*g.asked, strings.Join(c.Args, " "))
	}
	if g.failed != nil {
		if c.Stderr != nil {
			_, _ = io.WriteString(c.Stderr, g.said)
		}
		return nil, g.failed
	}
	var listed []string
	if slices.Contains(args, "--cached") {
		listed = append(listed, g.tracked...)
	}
	if slices.Contains(args, "--others") {
		listed = append(listed, g.untracked...)
		if !slices.Contains(args, "--exclude-standard") {
			listed = append(listed, g.ignored...)
		}
	}
	if i := slices.Index(args, "--"); i >= 0 {
		listed = slices.DeleteFunc(listed, func(f string) bool { return !slices.Contains(args[i+1:], f) })
	}
	return []byte(strings.Join(listed, "\n") + "\n"), nil
}

// files writes an empty file at each path under top, and returns them.
func files(t *testing.T, top string, paths ...string) []string {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(top, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths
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
	tracked := files(t, top, "docs/Caddyfile", "packaging/Caddyfile", "deploy.example.com/Caddyfile")
	repo, ok, err := BoxRepo(context.Background(), gitTop{top: top, tracked: tracked}, filepath.Join(top, "docs"))
	if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"deploy.example.com"}) || repo.Here != "" {
		t.Fatalf("BoxRepo = %+v, %v, %v; want the one dotted box, and docs not a box", repo, ok, err)
	}
	if repo, ok, err := BoxRepo(context.Background(), gitTop{top: top, tracked: tracked[:2]}, top); ok || err != nil {
		t.Fatalf("a repository whose only Caddyfiles are in docs/ and packaging/ is a box repository: %+v, %v", repo, err)
	}
}

// The boxes are the files git tracks or would add: a directory git
// ignores is no box, though it holds a Caddyfile, and one made and not
// yet committed is. bin/check and signer add list them so.
func TestBoxRepoIsWhatGitLists(t *testing.T) {
	top := realTemp(t)
	g := gitTop{top: top,
		tracked:   files(t, top, "b.example.com/Caddyfile"),
		untracked: files(t, top, "a.example.com/Caddyfile"),
		ignored:   files(t, top, "old.example.com/Caddyfile"),
	}
	files(t, top, "old.example.com/apps/x")
	for dir, here := range map[string]string{
		top:                                 "",
		filepath.Join(top, "a.example.com"): "a.example.com",
		filepath.Join(top, "old.example.com", "apps"): "",
	} {
		repo, ok, err := BoxRepo(context.Background(), g, dir)
		if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com", "b.example.com"}) || repo.Here != here || !slices.Equal(repo.Unlisted, []string{"old.example.com"}) {
			t.Errorf("from %s: %+v, %v, %v; want the tracked box and the new one, not the ignored one, which is unlisted, here %q", dir, repo, ok, err, here)
		}
	}
	// A repository whose only box git ignores is no box repository, and
	// says which it passed over.
	if repo, ok, err := BoxRepo(context.Background(), gitTop{top: top, ignored: g.ignored}, top); ok || err != nil || !slices.Equal(repo.Unlisted, []string{"a.example.com", "b.example.com", "old.example.com"}) {
		t.Errorf("an ignored box makes a box repository, or is not said: %+v, %v", repo, err)
	}
}

// A Caddyfile git tracks and the working tree has deleted is on its
// way out, as bin/check and signer add read it: not a box, and the
// shell inside what is left of its directory is in no box.
func TestBoxRepoDeletedHere(t *testing.T) {
	top := realTemp(t)
	g := gitTop{top: top, tracked: files(t, top, "a.example.com/Caddyfile", "gone.example.com/Caddyfile", "gone.example.com/apps/x")}
	if err := os.Remove(filepath.Join(top, "gone.example.com", "Caddyfile")); err != nil {
		t.Fatal(err)
	}
	repo, ok, err := BoxRepo(context.Background(), g, filepath.Join(top, "gone.example.com", "apps"))
	if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"a.example.com"}) || repo.Here != "" {
		t.Fatalf("BoxRepo = %+v, %v, %v; want a.example.com alone, and no box here", repo, ok, err)
	}
}

// A repository git finds and whose boxes cannot be listed is said, with
// git's words: it may be a box repository, so it is neither one nor not
// one.
func TestBoxRepoListingFails(t *testing.T) {
	top := realTemp(t)
	g := gitTop{top: top, tracked: files(t, top, "a.example.com/Caddyfile"), failed: errors.New("exit status 128"), said: "error: bad signature\nfatal: index file corrupt\n"}
	repo, ok, err := BoxRepo(context.Background(), g, top)
	if ok || err == nil || err.Error() != "git ls-files: exit status 128: error: bad signature; fatal: index file corrupt" {
		t.Fatalf("BoxRepo = %+v, %v, %v; want git's failure, said", repo, ok, err)
	}
	// A top level that cannot be read is said too.
	g = gitTop{top: filepath.Join(top, "gone")}
	if repo, ok, err := BoxRepo(context.Background(), g, top); ok || err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("BoxRepo = %+v, %v, %v; want the top's error", repo, ok, err)
	}
}

// git is asked of each dotted directory's Caddyfile at the top and of
// nothing else, so it walks no other directory: not a file's, nor a
// link's, which git does not follow. With no such directory it is not
// asked at all.
func TestBoxRepoAsksOfTheCandidates(t *testing.T) {
	top := realTemp(t)
	var asked []string
	g := gitTop{top: top, tracked: files(t, top, "a.example.com/Caddyfile", "docs/Caddyfile", "build/x/y/z"), asked: &asked}
	files(t, top, "b.example.com/apps/x", "notes.example.com.txt")
	if err := os.Symlink("b.example.com", filepath.Join(top, "c.example.com")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := BoxRepo(context.Background(), g, top); !ok || err != nil {
		t.Fatalf("BoxRepo: %v, %v", ok, err)
	}
	want := "-c core.fsmonitor=false -c core.quotePath=false ls-files --cached --others --exclude-standard -- a.example.com/Caddyfile b.example.com/Caddyfile"
	if !slices.Equal(asked, []string{want}) {
		t.Errorf("git asked %q, want %q", asked, want)
	}
	asked = nil
	if err := os.RemoveAll(filepath.Join(top, "a.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(top, "b.example.com")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := BoxRepo(context.Background(), g, top); ok || err != nil || asked != nil {
		t.Errorf("no dotted directory: %v, %v, git asked %q", ok, err, asked)
	}
}

// Boxes come by name, whatever git's order: a path sorts
// a.example.com.au/ before a.example.com/.
func TestBoxRepoByName(t *testing.T) {
	top := realTemp(t)
	g := gitTop{top: top, tracked: files(t, top, "a.example.com.au/Caddyfile", "a.example.com/Caddyfile")}
	repo, ok, err := BoxRepo(context.Background(), g, top)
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
	// dir.example.com/Caddyfile as git lists a tracked file the working
	// tree has made a directory.
	g := gitTop{top: top, tracked: append(files(t, top, "a.example.com/Caddyfile", "a.example.com/apps/x"), "dir.example.com/Caddyfile")}
	outside := realTemp(t)
	for dir, here := range map[string]string{
		filepath.Join(top, "a.example.com", "apps"): "a.example.com",
		filepath.Join(top, "a.example.com"):         "a.example.com",
		top:                                         "",
		filepath.Join(top, "dir.example.com"):       "",
		outside:                                     "",
	} {
		repo, ok, err := BoxRepo(context.Background(), g, dir)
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

// TestBoxRepoRealGit is BoxRepo and BoxFiles against git itself, whose
// answers the rest of this file models: what it ignores, what it does
// not follow, an unmerged Caddyfile (listed once a stage), a pathspec
// GIT_ICASE_PATHSPECS widens, the order it lists in, and a name it would
// quote. And the repository's own core.fsmonitor, a program ls-files
// would run, is not run.
func TestBoxRepoRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("SKIPPED — NOT TESTED HERE: no git")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("SKIPPED — NOT TESTED HERE: no sh for a core.fsmonitor program")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_ICASE_PATHSPECS"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	top := realTemp(t)
	git := func(stdin string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = top
		cmd.Stdin = strings.NewReader(stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("", "init", "-q")
	files(t, top, "tracked.example.com/Caddyfile", "gone.example.com/Caddyfile", "a.example.com/x", "A.example.com/Caddyfile")
	git("", "add", ".")
	if err := os.Remove(filepath.Join(top, "gone.example.com", "Caddyfile")); err != nil {
		t.Fatal(err)
	}
	files(t, top, "conflict.example.com/Caddyfile")
	empty := "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	git("", "hash-object", "-w", "conflict.example.com/Caddyfile")
	git("100644 "+empty+" 1\tconflict.example.com/Caddyfile\n100644 "+empty+" 2\tconflict.example.com/Caddyfile\n100644 "+empty+" 3\tconflict.example.com/Caddyfile\n", "update-index", "--index-info")
	files(t, top, "new.example.com/Caddyfile", "old.example.com/Caddyfile", "nested.example.com/Caddyfile", "é.example/Caddyfile")
	if err := os.WriteFile(filepath.Join(top, ".gitignore"), []byte("old.example.com/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("", "-C", "nested.example.com", "init", "-q")
	if err := os.Symlink("tracked.example.com", filepath.Join(top, "link.example.com")); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(realTemp(t), "ran")
	monitor := filepath.Join(realTemp(t), "fsmonitor")
	if err := os.WriteFile(monitor, []byte("#!/bin/sh\necho ran >> '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git("", "config", "core.fsmonitor", monitor)

	for _, icase := range []string{"", "1"} {
		t.Setenv("GIT_ICASE_PATHSPECS", icase)
		repo, ok, err := BoxRepo(context.Background(), Exec{}, filepath.Join(top, "old.example.com"))
		if !ok || err != nil || !slices.Equal(repo.Boxes, []string{"conflict.example.com", "new.example.com", "tracked.example.com"}) || repo.Here != "" ||
			!slices.Equal(repo.Unlisted, []string{"link.example.com", "nested.example.com", "old.example.com"}) {
			t.Errorf("GIT_ICASE_PATHSPECS=%q: %+v, %v, %v; want the tracked, unmerged and new boxes once each, the ignored, linked and nested ones unlisted", icase, repo, ok, err)
		}
	}
	// signer add's listing: every <dir>/Caddyfile, in byte order, once
	// each, names as they are.
	all, err := BoxFiles(context.Background(), Exec{}, top)
	want := []string{"A.example.com/Caddyfile", "conflict.example.com/Caddyfile", "gone.example.com/Caddyfile", "new.example.com/Caddyfile", "tracked.example.com/Caddyfile", "é.example/Caddyfile"}
	if err != nil || !slices.Equal(all, want) {
		t.Errorf("BoxFiles = %q, %v; want %q", all, err, want)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the repository's core.fsmonitor program ran")
	}
}
