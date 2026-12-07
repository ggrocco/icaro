//go:build linux

package creds

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"icaro/internal/paths"
)

// whiteout leaves what overlayfs leaves in the upper layer when the session
// deletes a file or directory that comes from the seed: a character
// device 0/0. Linux lets anyone create one (since 5.8), so this needs no
// privileges.
func whiteout(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mknod(path, syscall.S_IFCHR|0o600, 0); err != nil {
		t.Skipf("cannot create a whiteout here: %v", err)
	}
}

// overlayHome is an overlay session of profile over a seed holding files.
func overlayHome(t *testing.T, profile string, files map[string]string) (*Homes, string) {
	t.Helper()
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeOverlay, Volumes: &fakeVolumes{}}
	seed, err := h.EnsureSeed(profile)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(seed, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Prepare(context.Background(), profile, "S"); err != nil {
		t.Fatal(err)
	}
	return h, h.writable(profile, "S")
}

func regular(t *testing.T, path string) string {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("%s must be a regular file: %v %v", path, fi, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A config file the agent deleted from the seed is configured again on the
// next start, from the seed as a new session would see it, instead of
// failing the start.
func TestConfigureOverWhiteoutFiles(t *testing.T) {
	t.Parallel()
	h, upper := overlayHome(t, "claude", map[string]string{
		".claude.json":      `{"userID":"u"}`,
		".claude/CLAUDE.md": "# mine\n",
	})
	if err := os.Mkdir(filepath.Join(upper, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	whiteout(t, filepath.Join(upper, ".claude.json"))
	whiteout(t, filepath.Join(upper, ".claude", "CLAUDE.md"))

	files := h.SessionFiles("claude", "S")
	if b, ok, err := files.Read(".claude.json"); err != nil || !ok || string(b) != `{"userID":"u"}` {
		t.Fatalf("a whiteout reads as the seed's file: %q %v %v", b, ok, err)
	}
	agent, _ := LookupAgent("claude")
	if err := agent.Configure(files, true, "Accept handoffs."); err != nil {
		t.Fatalf("a whiteout must not fail the start: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(regular(t, filepath.Join(upper, ".claude.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["userID"] != "u" || cfg["mcpServers"].(map[string]any)["icaro"] == nil {
		t.Fatalf("%v", cfg)
	}
	md := regular(t, filepath.Join(upper, ".claude", "CLAUDE.md"))
	if !strings.HasPrefix(md, "# mine\n") || !strings.Contains(md, "Accept handoffs.") {
		t.Fatalf("%q", md)
	}
}

// A whole directory the agent deleted from the seed (.codex here) is a
// whiteout too. The write puts a directory back in its place, so the
// seed's copy shows through again, as Read assumed.
func TestConfigureOverAWhiteoutDirectory(t *testing.T) {
	t.Parallel()
	h, upper := overlayHome(t, "codex", map[string]string{
		".codex/config.toml": "model = \"m\"\n",
		".codex/AGENTS.md":   "# mine\n",
	})
	whiteout(t, filepath.Join(upper, ".codex"))

	agent, _ := LookupAgent("codex")
	if err := agent.Configure(h.SessionFiles("codex", "S"), true, "P"); err != nil {
		t.Fatalf("a deleted directory must not fail the start: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(upper, ".codex")); err != nil || !fi.IsDir() {
		t.Fatalf("the whiteout is replaced by a directory: %v %v", fi, err)
	}
	toml := regular(t, filepath.Join(upper, ".codex", "config.toml"))
	if !strings.Contains(toml, `model = "m"`) || strings.Count(toml, "[mcp_servers.icaro]") != 1 {
		t.Fatalf("%q", toml)
	}
	if md := regular(t, filepath.Join(upper, ".codex", "AGENTS.md")); !strings.HasPrefix(md, "# mine\n") || !strings.Contains(md, "P") {
		t.Fatalf("%q", md)
	}
}

// Only a 0/0 device is a whiteout: anything else that is not a regular
// file still fails the start, as in hostile_test.go.
func TestIsWhiteout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	whiteout(t, filepath.Join(dir, "wo"))
	for name, want := range map[string]bool{"wo": true, "f": false, "d": false} {
		switch name {
		case "f":
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		case "d":
			if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := isWhiteout(fi); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	fi, err := os.Stat("/dev/null")
	if err != nil {
		t.Skip(err)
	}
	if isWhiteout(fi) {
		t.Error("/dev/null is a device, not a whiteout")
	}
}
