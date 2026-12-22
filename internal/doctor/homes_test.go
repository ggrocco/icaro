package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/paths"
)

// TestHomeOwnersCheck: a session or bot home layer that belongs to another
// uid (Docker gave it the image's owner before home volumes were mounted
// with nocopy) is an error that names the paths and the chown to run.
func TestHomeOwnersCheck(t *testing.T) {
	l := paths.New(t.TempDir())
	session := filepath.Join(l.Home("shell"), "sessions", "S1", "upper")
	other := filepath.Join(l.Home("claude"), "sessions", "S2", "upper")
	bot := filepath.Join(l.Bot("B1"), "home", "upper")
	copyHome := filepath.Join(l.Home("codex"), "sessions", "S3", "home")
	for _, d := range []string{session, other, bot, copyHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	owners := map[string]int{session: 1000, bot: 1000, copyHome: 1000}
	t.Cleanup(func() { daemonIDs, ownerOf = osIDs, osOwner })
	daemonIDs = func() (int, int) { return 1001, 1001 }
	ownerOf = func(fi os.FileInfo, p string) (int, bool) {
		if uid, ok := owners[p]; ok {
			return uid, true
		}
		return 1001, true
	}

	res := HomeOwnersCheck(l).Run(context.Background())
	if res.Severity != Error {
		t.Fatalf("%+v", res)
	}
	for _, want := range []string{"2 home layer(s)", "sudo chown -R 1001:1001 " + bot + " " + session, "uid 1000"} {
		if !strings.Contains(res.Detail, want) {
			t.Errorf("detail lacks %q: %s", want, res.Detail)
		}
	}
	if strings.Contains(res.Detail, other) || strings.Contains(res.Detail, copyHome) {
		t.Errorf("only overlay layers of another owner are listed: %s", res.Detail)
	}
	if res.Fix != nil {
		t.Error("the daemon cannot chown another user's files; there is no automatic fix")
	}

	owners = map[string]int{}
	if res := HomeOwnersCheck(l).Run(context.Background()); res.Severity != OK || !strings.Contains(res.Detail, "uid 1001") {
		t.Fatalf("%+v", res)
	}

	// A root daemon hands layers to the session user itself, and nothing
	// stops it removing them.
	owners = map[string]int{session: 1000}
	daemonIDs = func() (int, int) { return 0, 0 }
	if res := HomeOwnersCheck(l).Run(context.Background()); res.Severity != OK {
		t.Fatalf("root daemon: %+v", res)
	}

	// No state root yet, or an owner the platform cannot tell.
	daemonIDs = func() (int, int) { return 1001, 1001 }
	if res := HomeOwnersCheck(paths.New(filepath.Join(t.TempDir(), "missing"))).Run(context.Background()); res.Severity != OK {
		t.Fatalf("missing root: %+v", res)
	}
	ownerOf = func(os.FileInfo, string) (int, bool) { return 0, false }
	if res := HomeOwnersCheck(l).Run(context.Background()); res.Severity != OK {
		t.Fatalf("unknown owner: %+v", res)
	}
}

func TestOSOwner(t *testing.T) {
	dir := t.TempDir()
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	uid, ok := osOwner(fi, dir)
	if want, _ := osIDs(); ok && uid != want {
		t.Fatalf("owner %d, want %d", uid, want)
	}
}
