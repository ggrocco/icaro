//go:build unix

package creds

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"icaro/internal/paths"
	"icaro/internal/safefile"
)

// A session's home layer outlives its container: the agent writes it, and
// on the next start the daemon reads it on the host and writes Ícaro's
// configuration back into it. Nothing the agent leaves there may make the
// daemon read or write a host file outside the layer, or block it.

// within fails the test when fn has not returned after a few seconds,
// instead of hanging the test binary on a blocked open.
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
		t.Fatal("blocked on a file the agent left in its home")
	}
}

// hostFiles snapshots a host directory outside every home, so a test can
// tell that nothing there was written, created or replaced. The hostile
// cases only ever aim at its top level.
func hostFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestConfigureNeverLeavesTheHomeLayer(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{ModeCopy, ModeOverlay} {
		cases := []struct {
			name  string
			agent string
			plant func(t *testing.T, layer, host string)
			want  error
		}{
			{"notes symlinked to a host file", "claude", func(t *testing.T, layer, host string) {
				mustSymlink(t, filepath.Join(host, "bashrc"), filepath.Join(layer, ".claude", "CLAUDE.md"))
			}, nil},
			{"relative symlink out of the layer", "claude", func(t *testing.T, layer, host string) {
				rel, err := filepath.Rel(filepath.Join(layer, ".claude"), filepath.Join(host, "bashrc"))
				if err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, rel, filepath.Join(layer, ".claude", "CLAUDE.md"))
			}, nil},
			{"dangling symlink to a new host file", "claude", func(t *testing.T, layer, host string) {
				mustSymlink(t, filepath.Join(host, "planted"), filepath.Join(layer, ".claude.json"))
			}, nil},
			{"config directory symlinked to the host", "codex", func(t *testing.T, layer, host string) {
				if err := os.RemoveAll(filepath.Join(layer, ".codex")); err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, host, filepath.Join(layer, ".codex"))
			}, nil},
			{"fifo", "claude", func(t *testing.T, layer, _ string) {
				if err := syscall.Mkfifo(filepath.Join(layer, ".claude.json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}, safefile.ErrNotRegular},
			{"over the cap", "claude", func(t *testing.T, layer, _ string) {
				f, err := os.Create(filepath.Join(layer, ".claude.json"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = f.Close() }()
				if err := f.Truncate(maxHomeFileSize + 1); err != nil {
					t.Fatal(err)
				}
			}, safefile.ErrTooLarge},
		}
		for _, c := range cases {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				h := &Homes{Layout: paths.New(t.TempDir()), Mode: mode, Volumes: &fakeVolumes{}}
				if _, err := h.Prepare(context.Background(), c.agent, "S"); err != nil {
					t.Fatal(err)
				}
				layer := h.writable(c.agent, "S")
				for _, d := range []string{".claude", ".codex"} {
					if err := os.MkdirAll(filepath.Join(layer, d), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				host := t.TempDir()
				if err := os.WriteFile(filepath.Join(host, "bashrc"), []byte("export PATH\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				c.plant(t, layer, host)
				before := hostFiles(t, host)
				agent, err := LookupAgent(c.agent)
				if err != nil {
					t.Fatal(err)
				}
				within(t, func() { err = agent.Configure(h.SessionFiles(c.agent, "S"), true, "hi") })
				if after := hostFiles(t, host); !sameFiles(before, after) {
					t.Fatalf("a host file outside the layer changed:\nbefore %v\nafter  %v", before, after)
				}
				if err == nil {
					t.Fatal("Configure must refuse what the agent left")
				}
				t.Logf("refused: %v", err)
				if c.want != nil && !errors.Is(err, c.want) {
					t.Fatalf("%v, want %v", err, c.want)
				}
			})
		}
	}
}

// The seed is written by `icaro login`, which runs the agent's own CLI, so
// it gets the same treatment when a session layer falls through to it.
func TestConfigureRefusesASymlinkInTheSeed(t *testing.T) {
	t.Parallel()
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeOverlay, Volumes: &fakeVolumes{}}
	seed, err := h.EnsureSeed("claude")
	if err != nil {
		t.Fatal(err)
	}
	host := t.TempDir()
	victim := filepath.Join(host, "bashrc")
	if err := os.WriteFile(victim, []byte("export PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(seed, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, victim, filepath.Join(seed, ".claude", "CLAUDE.md"))
	if _, err := h.Prepare(context.Background(), "claude", "S"); err != nil {
		t.Fatal(err)
	}
	agent, _ := LookupAgent("claude")
	if err := agent.Configure(h.SessionFiles("claude", "S"), false, "hi"); err == nil || !strings.Contains(err.Error(), "profile seed: ") {
		t.Fatalf("a seed symlink out of the seed must be refused, naming the seed: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "export PATH\n" {
		t.Fatalf("the host file was written: %q", b)
	}
}

// Write replaces whatever the agent left at the name, never writing
// through it, and refuses a path through a directory that leads out.
func TestHomeWriteReplacesWhatTheAgentLeft(t *testing.T) {
	t.Parallel()
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
	if _, err := h.Prepare(context.Background(), "claude", "S"); err != nil {
		t.Fatal(err)
	}
	layer := h.writable("claude", "S")
	host := t.TempDir()
	victim := filepath.Join(host, "bashrc")
	if err := os.WriteFile(victim, []byte("export PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, victim, filepath.Join(layer, "link"))
	mustSymlink(t, filepath.Join(host, "new"), filepath.Join(layer, "dangling"))
	mustSymlink(t, host, filepath.Join(layer, "dir"))
	if err := syscall.Mkfifo(filepath.Join(layer, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(layer, "adir"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := hostFiles(t, host)

	for _, name := range []string{"link", "dangling", "fifo"} {
		within(t, func() { err := h.Write("claude", "S", name, []byte("ours")); _ = err })
		fi, err := os.Lstat(filepath.Join(layer, name))
		if err != nil || !fi.Mode().IsRegular() {
			t.Fatalf("%s must be replaced by a regular file: %v %v", name, fi, err)
		}
		if b, _ := os.ReadFile(filepath.Join(layer, name)); string(b) != "ours" || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %q %v", name, b, fi.Mode())
		}
	}
	if err := h.Write("claude", "S", "dir/x", []byte("ours")); err == nil {
		t.Fatal("a directory symlinked out of the layer must be refused")
	}
	if err := h.Write("claude", "S", "adir", []byte("ours")); err == nil {
		t.Fatal("a directory is not replaced by a file")
	}
	if after := hostFiles(t, host); !sameFiles(before, after) {
		t.Fatalf("a host file changed:\nbefore %v\nafter  %v", before, after)
	}
	entries, err := os.ReadDir(layer)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".icaro-") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

// Symlinks that stay inside the layer are ordinary home layout: read
// through them as the agent sees them. A write replaces the link and
// leaves its target as it was.
func TestHomeReadFollowsSymlinksInsideTheLayer(t *testing.T) {
	t.Parallel()
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
	if _, err := h.Prepare(context.Background(), "claude", "S"); err != nil {
		t.Fatal(err)
	}
	layer := h.writable("claude", "S")
	if err := os.WriteFile(filepath.Join(layer, "real.json"), []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "real.json", filepath.Join(layer, ".claude.json"))
	if b, ok, err := h.Read("claude", "S", ".claude.json"); err != nil || !ok || string(b) != `{"a":1}` {
		t.Fatalf("%q %v %v", b, ok, err)
	}
	if err := h.Write("claude", "S", ".claude.json", []byte(`{"a":2}`)); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(layer, ".claude.json")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the link is replaced by a regular file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(layer, "real.json")); string(b) != `{"a":1}` {
		t.Fatalf("the link's target was written: %q", b)
	}
}

// A bot's layer is agent-written and kept across restarts like a
// session's, so its config files are read and written the same way.
func TestBotFilesNeverLeaveTheLayer(t *testing.T) {
	t.Parallel()
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
	m, err := h.PrepareBot(context.Background(), "claude", "b_1")
	if err != nil {
		t.Fatal(err)
	}
	host := t.TempDir()
	victim := filepath.Join(host, "bashrc")
	if err := os.WriteFile(victim, []byte("export PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, victim, filepath.Join(m.Dir, ".claude.json"))
	before := hostFiles(t, host)
	files := h.BotFiles("claude", "b_1")
	if _, _, err := files.Read(".claude.json"); err == nil || !strings.HasPrefix(err.Error(), "bot home: ") {
		t.Fatalf("a symlink out of the bot's layer must not be read: %v", err)
	}
	if err := files.Write(".claude.json", []byte("ours")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(m.Dir, ".claude.json")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the link must be replaced by a regular file: %v %v", fi, err)
	}
	if after := hostFiles(t, host); !sameFiles(before, after) {
		t.Fatalf("a host file changed:\nbefore %v\nafter  %v", before, after)
	}
	if err := files.Write("../x", nil); err == nil {
		t.Fatal("a path out of the layer is refused")
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
