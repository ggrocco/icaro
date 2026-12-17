package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefault(t *testing.T) {
	t.Setenv(RootEnv, "/custom/root")
	if got := Default().Root; got != "/custom/root" {
		t.Fatalf("env root = %q", got)
	}

	t.Setenv(RootEnv, "")
	t.Setenv("HOME", "/home/someone")
	if got := Default().Root; got != filepath.Join("/home/someone", ".icaro") {
		t.Fatalf("home root = %q", got)
	}

	// Without a resolvable home the layout falls back to a relative root.
	t.Setenv("HOME", "")
	if _, err := os.UserHomeDir(); err == nil {
		t.Skip("home directory still resolvable on this platform")
	}
	if got := Default().Root; got != ".icaro" {
		t.Fatalf("fallback root = %q", got)
	}
}

func TestLayout(t *testing.T) {
	l := New("/r")
	for got, want := range map[string]string{
		l.RunDir():               "/r/run",
		l.Lock():                 "/r/run/icaro.lock",
		l.PID():                  "/r/run/icaro.pid",
		l.Socket():               "/r/run/icaro.sock",
		l.ConfigDir():            "/r/config",
		l.ConfigFile():           "/r/config/icaro.yaml",
		l.DB():                   "/r/config/icaro.db",
		l.Logs():                 "/r/logs",
		l.DaemonLog():            "/r/logs/daemon.log",
		l.Homes():                "/r/home",
		l.Home("default"):        "/r/home/default",
		l.Worktrees():            "/r/worktrees",
		l.Repos():                "/r/repos",
		l.Runs():                 "/r/runs",
		l.Integrations():         "/r/integrations",
		l.Secrets():              "/r/secrets",
		l.Previews():             "/r/previews",
		l.Skills():               "/r/skills",
		l.Backups():              "/r/backups",
		l.Bots():                 "/r/bots",
		l.Bot("b_1"):             "/r/bots/b_1",
		l.BotBrowser("b_1"):      "/r/bots/b_1/browser",
		l.BotDownloads("b_1"):    "/r/bots/b_1/downloads",
		l.BotUploads("b_1"):      "/r/bots/b_1/uploads",
		l.BotBrowserLog("b_1"):   "/r/bots/b_1/browser.log",
		l.SessionComputer("s_1"): "/r/computers/s_1",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestEnsureCreatesPrivateDirs(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "root"))
	// A pre-existing, too-open directory is tightened.
	if err := os.MkdirAll(l.Logs(), 0o755); err != nil { //nolint:gosec // deliberately too open

		t.Fatal(err)
	}
	if err := l.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, d := range l.PrivateDirs() {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v", d, fi.Mode())
		}
	}
}

func TestEnsureFails(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	// A file where a directory should be makes MkdirAll fail.
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New(root).Ensure(); err == nil {
		t.Fatal("Ensure over a file must fail")
	}
}

func TestResolve(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	want, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	// An existing path through a symlink, and a missing one under it,
	// resolve the same before and after the directory exists.
	for in, out := range map[string]string{
		link:                                want,
		filepath.Join(link, "gone/x"):       filepath.Join(want, "gone", "x"),
		filepath.Join(link, "a", "..", "b"): filepath.Join(want, "b"),
	} {
		if got, err := Resolve(in); err != nil || got != out {
			t.Errorf("Resolve(%q) = %q, %v; want %q", in, got, err, out)
		}
	}
	// Relative paths are taken from the working directory.
	t.Chdir(link)
	if got, err := Resolve("sub"); err != nil || got != filepath.Join(want, "sub") {
		t.Errorf("Resolve(sub) = %q, %v", got, err)
	}
}

func TestResolveWithoutAWorkingDirectory(t *testing.T) {
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Skip("cannot remove the working directory here:", err)
	}
	if _, err := os.Getwd(); err == nil {
		t.Skip("this platform still reports a working directory")
	}
	if _, err := Resolve("x"); err == nil {
		t.Fatal("a relative path with no working directory resolved")
	}
}
