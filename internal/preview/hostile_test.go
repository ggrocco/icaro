//go:build unix

package preview

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"icaro/internal/safefile"
)

// An agent controls its worktree, so every file the daemon hashes or
// parses there may be hostile. None of these may stall the caller: the
// watcher scans every session's worktree in one loop.

// within fails the test when fn has not returned after a few seconds,
// instead of hanging the whole test binary on a blocked read.
func within(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a hostile worktree file")
	}
}

func hostileWorktree(t *testing.T, plant func(dir string)) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "compose.yaml", "services: {web: {image: x}}\n")
	plant(dir)
	return dir
}

func TestConfigHashRefusesHostileFiles(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(outside, []byte("TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		plant func(dir string)
		want  error
		msg   string
	}{
		{"fifo", func(dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, ".env"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, safefile.ErrNotRegular, ".env"},
		{"symlink to /dev/zero", func(dir string) {
			if err := os.Symlink("/dev/zero", filepath.Join(dir, "package-lock.json")); err != nil {
				t.Fatal(err)
			}
		}, nil, "package-lock.json"},
		{"symlink out of the worktree", func(dir string) {
			if err := os.Symlink(outside, filepath.Join(dir, ".env")); err != nil {
				t.Fatal(err)
			}
		}, nil, ".env"},
		{"relative symlink out of the worktree", func(dir string) {
			if err := os.Symlink(filepath.Join("..", "..", filepath.Base(filepath.Dir(outside)), "secret.env"), filepath.Join(dir, "yarn.lock")); err != nil {
				t.Fatal(err)
			}
		}, nil, "yarn.lock"},
		{"directory", func(dir string) {
			if err := os.Mkdir(filepath.Join(dir, "requirements-dir.txt"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, safefile.ErrNotRegular, "requirements-dir.txt"},
		{"over the cap", func(dir string) {
			f, err := os.Create(filepath.Join(dir, "go.sum"))
			if err != nil {
				t.Fatal(err)
			}
			// Sparse: the size is real, the disk use is not.
			if err := f.Truncate(maxConfigFileSize + 1); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
		}, safefile.ErrTooLarge, "go.sum"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := hostileWorktree(t, c.plant)
			var err error
			within(t, func() { _, err = ConfigHash(dir) })
			if err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("ConfigHash must refuse %s: %v", c.name, err)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
		})
	}
}

// Symlinks that stay inside the worktree are followed: they are ordinary
// project layout (.env -> .env.local), and missing ones are skipped.
func TestConfigHashFollowsSymlinksInsideTheWorktree(t *testing.T) {
	t.Parallel()
	dir := hostileWorktree(t, func(dir string) {
		write(t, dir, ".env.local", "A=1\n")
		if err := os.Symlink(".env.local", filepath.Join(dir, ".env")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("nowhere", filepath.Join(dir, "go.sum")); err != nil {
			t.Fatal(err)
		}
	})
	before, err := ConfigHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, ".env.local", "A=2\n")
	if after, err := ConfigHash(dir); err != nil || after == before {
		t.Fatalf("an edit behind an in-tree symlink must change the hash: %v", err)
	}
}

// The watcher scans every worktree in one pass: a hostile one is left
// out, and the others still get their hashes.
func TestScanSkipsHostileWorktree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	good := worktree(t, root, "good", "services: {web: {image: x}}\n")
	for i, plant := range []func(dir string) error{
		func(dir string) error { return syscall.Mkfifo(filepath.Join(dir, ".env"), 0o600) },
		func(dir string) error { return os.Symlink("/dev/zero", filepath.Join(dir, "package-lock.json")) },
	} {
		bad := worktree(t, root, fmt.Sprintf("bad%d", i), "services: {web: {image: x}}\n")
		if err := plant(bad); err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]string
	within(t, func() { got = Scan([]string{root}) })
	if len(got) != 1 || got[norm(good)] == "" {
		t.Fatalf("only the good worktree is a candidate: %v", got)
	}
}

// Without the docker CLI the daemon parses the compose files itself; they
// get the same treatment.
func TestLoadProjectFallbackRefusesHostileCompose(t *testing.T) {
	t.Parallel()
	e := newFailEnv(t).start()
	e.compose.setConfigErr(fmt.Errorf("docker: %w", exec.ErrNotFound))
	outside := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(outside, []byte("services: {web: {image: x}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	escaping := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(escaping, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	var err error
	within(t, func() { _, err = e.m.Lint(e.ctx, escaping) })
	if err == nil || !strings.Contains(err.Error(), "compose.yaml") {
		t.Fatalf("a compose file outside the worktree must be refused: %v", err)
	}

	big := t.TempDir()
	f, err := os.Create(filepath.Join(big, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxConfigFileSize + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	within(t, func() { _, err = e.m.Lint(e.ctx, big) })
	if !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("an oversized compose file must be refused: %v", err)
	}
}
