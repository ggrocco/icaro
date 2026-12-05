//go:build unix

package container

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The worktree's .git file is read on the host when a session container
// is created, and anything with write access to the worktree (a preview
// stack mounts it) can replace it. A FIFO, a device or a file outside the
// worktree names no admin directory, and none of them blocks.
func TestWorktreeAdminRefusesHostileDotGit(t *testing.T) {
	t.Parallel()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	gitDir := filepath.Join(root, ".git")
	admin := filepath.Join(gitDir, "worktrees", "a")
	if err := os.MkdirAll(admin, 0o700); err != nil {
		t.Fatal(err)
	}
	// A valid gitdir line outside the worktree: read through a symlink it
	// would name the admin directory.
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("gitdir: "+admin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(p string) error{
		"fifo":     func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"dev-zero": func(p string) error { return os.Symlink("/dev/zero", p) },
		"outside":  func(p string) error { return os.Symlink(outside, p) },
		"oversized": func(p string) error {
			f, err := os.Create(p)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			if _, err := f.WriteString("gitdir: " + admin + "\n"); err != nil {
				return err
			}
			return f.Truncate(maxDotGitSize + 1)
		},
	}
	for name, plant := range cases {
		ws := filepath.Join(root, "ws-"+name)
		if err := os.Mkdir(ws, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := plant(filepath.Join(ws, ".git")); err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 1)
		go func() { got <- worktreeAdmin(ws, gitDir) }()
		select {
		case a := <-got:
			if a != "" {
				t.Errorf("%s: names admin directory %q", name, a)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: worktreeAdmin blocked", name)
		}
	}
}
