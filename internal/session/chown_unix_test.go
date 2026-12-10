//go:build unix

package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A root daemon hands a session's paths to the container user, whatever
// uid the tests run as; a non-root daemon leaves them alone.
func TestChownForContainer(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 4242, 4242
	}
	owner := func() int {
		t.Helper()
		fi, err := os.Lstat(file)
		if err != nil {
			t.Fatal(err)
		}
		return int(fi.Sys().(*syscall.Stat_t).Uid)
	}
	before := owner()
	m := &Manager{o: Options{UID: uid, GID: gid}}

	daemonUID = func() int { return 1000 }
	m.chownForContainer(dir)
	if owner() != before {
		t.Fatal("a non-root daemon changed ownership")
	}

	daemonUID = func() int { return 0 }
	defer func() { daemonUID = os.Getuid }()
	m.chownForContainer(dir, filepath.Join(dir, "missing"))
	if owner() != uid {
		t.Fatalf("owner %d, want %d", owner(), uid)
	}

	// The same through a root, for a workspace a running bot may change.
	if err := os.Chown(file, before, before); err != nil && os.Getuid() == 0 {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	daemonUID = func() int { return 1000 }
	m.chownInRoot(root, "f")
	if os.Getuid() == 0 && owner() != before {
		t.Fatal("a non-root daemon changed ownership in a root")
	}
	daemonUID = func() int { return 0 }
	m.chownInRoot(root, "f", "missing")
	if owner() != uid {
		t.Fatalf("owner in a root %d, want %d", owner(), uid)
	}
}

// A root daemon hands a profile's seed to the container user when a
// login begins: `icaro login` runs the agent CLI as that user, and it
// must write its login into the seed. A non-root daemon's seed is its
// own already.
func TestBeginLoginHandsTheSeedToTheContainerUser(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1, func(o *Options) { o.UID, o.GID = 4242, 4243 })
	seed, err := e.m.o.Homes.EnsureSeed("claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(seed, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	var got []string
	lchown = func(p string, uid, gid int) error {
		if uid != 4242 || gid != 4243 {
			t.Errorf("chown %s to %d:%d", p, uid, gid)
		}
		got = append(got, p)
		return nil
	}
	defer func() { lchown, daemonUID = os.Lchown, os.Getuid }()

	daemonUID = func() int { return 1000 }
	if err := e.m.BeginLogin(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	e.m.EndLogin("claude")
	if len(got) != 0 {
		t.Fatalf("a non-root daemon changed ownership: %v", got)
	}

	daemonUID = func() int { return 0 }
	if err := e.m.BeginLogin(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	e.m.EndLogin("claude")
	if want := []string{seed, filepath.Join(seed, ".claude")}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("chowned %v, want %v", got, want)
	}
}
