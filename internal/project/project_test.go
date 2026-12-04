package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil { //nolint:gosec // test git
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "-c", "user.email=t@example.com", "-c", "user.name=t", "add", ".")
	gitRun(t, root, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "init")
	return root
}

func TestIDForPath(t *testing.T) {
	root := repo(t)
	a, err := IDForPath(root)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := IDForPath(filepath.Join(root, "sub"))
	if a != b || !strings.HasPrefix(a, "p_") || len(a) != 18 {
		t.Fatalf("ids %s %s", a, b)
	}
	// A linked worktree shares the project.
	wt := filepath.Join(t.TempDir(), "wt")
	gitRun(t, root, "worktree", "add", "-q", "-b", "feat", wt)
	if c, _ := IDForPath(wt); c != a {
		t.Fatalf("worktree project %s != %s", c, a)
	}
	if Branch(wt) != "feat" || Branch(root) != "main" {
		t.Fatalf("branches %q %q", Branch(wt), Branch(root))
	}
	if top := TopLevel(filepath.Join(wt)); top == "" || filepath.Base(top) != "wt" {
		t.Fatalf("toplevel %q", top)
	}
	plain := t.TempDir()
	d, _ := IDForPath(plain)
	if d == a || Branch(plain) != "" {
		t.Fatal("non-repo dir")
	}
	if abs, _ := filepath.Abs(plain); TopLevel(plain) != abs {
		t.Fatalf("toplevel of a plain dir: %q", TopLevel(plain))
	}
	// The root hash takes the symlink-resolved path (macOS temp dirs live
	// under the /var -> /private/var link).
	resolved, err := filepath.EvalSymlinks(plain)
	if err != nil {
		t.Fatal(err)
	}
	if IDForRoot(resolved) != d || IDForRoot(resolved+"/") != d {
		t.Fatal("root hash")
	}
}

func TestDetachedHeadHasNoBranch(t *testing.T) {
	root := repo(t)
	gitRun(t, root, "checkout", "-q", "--detach")
	if b := Branch(root); b != "" {
		t.Fatalf("detached HEAD branch %q", b)
	}
}

func TestBareRepositoryNamesTheProject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	bare := filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil { //nolint:gosec // test git
		t.Fatalf("%v %s", err, out)
	}
	root, err := Root(bare)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(bare)
	if root != want {
		t.Fatalf("root %q, want %q", root, want)
	}
}

func TestRootOfAnUnresolvablePath(t *testing.T) {
	// A path that does not exist is still a project root: itself.
	missing := filepath.Join(t.TempDir(), "gone")
	root, err := Root(missing)
	if err != nil || root != missing {
		t.Fatalf("root %q %v", root, err)
	}
}

// A repository's own config (written by an agent in its worktree) must
// not make git run a program.
func TestGitIgnoresRepoFsmonitorAndHooks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil { //nolint:gosec // an executable fixture
		t.Fatal(err)
	}
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "config", "core.fsmonitor", hook)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(context.Background(), dir, "status", "--porcelain"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the repository's core.fsmonitor ran")
	}
}

func TestRelativePathWithoutAWorkingDirectory(t *testing.T) {
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Skip("cannot remove the working directory here:", err)
	}
	if _, err := os.Getwd(); err == nil {
		t.Skip("this platform still reports a working directory")
	}
	if _, err := IDForPath("x"); err == nil {
		t.Fatal("a relative path with no working directory resolved")
	}
}
