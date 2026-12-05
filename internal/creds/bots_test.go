package creds

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"icaro/internal/paths"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "<missing>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An overlay bot layer lives in the bot's directory, is kept and reused,
// and moves to a new profile's seed without the old login.
func TestBotOverlayLayer(t *testing.T) {
	ctx := context.Background()
	vols := &fakeVolumes{}
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeOverlay, Volumes: vols}
	m, err := h.PrepareBot(ctx, "claude", "b_1")
	if err != nil || m.Volume != BotVolumeName("b_1") || m.Volume != "icaro-bot-home-b_1" {
		t.Fatal(m, err)
	}
	home := filepath.Join(h.Layout.Bot("b_1"), "home")
	if h.BotHome("b_1") != home {
		t.Fatal(h.BotHome("b_1"))
	}
	if o := vols.created[m.Volume]["o"]; !strings.Contains(o, "lowerdir="+h.SeedDir("claude")) || !strings.Contains(o, "upperdir="+filepath.Join(home, "upper")) {
		t.Fatalf("%v", o)
	}
	if read(t, filepath.Join(home, botProfileFile)) != "claude" {
		t.Fatal("profile marker")
	}
	if h.BotHomeIsCopy("b_1") {
		t.Fatal("an overlay layer is not a copy")
	}
	// The catalog writes into the upper layer; the seed stays untouched.
	write(t, filepath.Join(h.SeedDir("claude"), ".claude", "settings.json"), "seed")
	files := h.BotFiles("claude", "b_1")
	if b, ok, err := files.Read(".claude/settings.json"); !ok || err != nil || string(b) != "seed" {
		t.Fatalf("the seed shows through: %q %v %v", b, ok, err)
	}
	if err := files.Write(".claude/CLAUDE.md", []byte("instructions")); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(home, "upper", ".claude", "CLAUDE.md")) != "instructions" {
		t.Fatal("instructions not in the layer")
	}
	// The CLI's state: a refreshed token and a transcript.
	write(t, filepath.Join(home, "upper", ".claude", ".credentials.json"), "refreshed")
	write(t, filepath.Join(home, "upper", ".claude", "projects", "t.jsonl"), "transcript")

	// Reused across a stop: nothing is removed.
	if _, err := h.PrepareBot(ctx, "claude", "b_1"); err != nil || len(vols.removed) != 0 {
		t.Fatal(err, vols.removed)
	}
	if read(t, filepath.Join(home, "upper", ".claude", ".credentials.json")) != "refreshed" {
		t.Fatal("the layer is kept")
	}

	// reset-login lets the seed's login show through again.
	got, err := h.ResetBotLogin("claude", "b_1", Agents["claude"])
	if err != nil || !slices.Equal(got, []string{".claude/.credentials.json"}) {
		t.Fatal(got, err)
	}
	if read(t, filepath.Join(home, "upper", ".claude", ".credentials.json")) != "<missing>" ||
		read(t, filepath.Join(home, "upper", ".claude", "projects", "t.jsonl")) != "transcript" {
		t.Fatal("reset-login removes the login only")
	}
	if got, err := h.ResetBotLogin("claude", "b_1", Agents["claude"]); err != nil || len(got) != 0 {
		t.Fatal("nothing left to reset", got, err)
	}

	// A new profile: the volume is re-made over its seed, and no login of
	// any agent stays in the layer.
	write(t, filepath.Join(home, "upper", ".claude", ".credentials.json"), "claude login")
	write(t, filepath.Join(home, "upper", ".codex", "auth.json"), "stale codex login")
	if _, err := h.PrepareBot(ctx, "codex", "b_1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vols.removed, []string{"icaro-bot-home-b_1"}) || !strings.Contains(vols.created[m.Volume]["o"], "lowerdir="+h.SeedDir("codex")) {
		t.Fatal(vols.removed, vols.created)
	}
	for _, f := range []string{".claude/.credentials.json", ".codex/auth.json"} {
		if read(t, filepath.Join(home, "upper", f)) != "<missing>" {
			t.Fatalf("%s crossed profiles", f)
		}
	}
	if read(t, filepath.Join(home, botProfileFile)) != "codex" || read(t, filepath.Join(home, "upper", ".claude", "projects", "t.jsonl")) != "transcript" {
		t.Fatal("the marker moves; the transcripts stay")
	}

	if err := h.ReleaseBot(ctx, "b_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) || vols.removed[len(vols.removed)-1] != "icaro-bot-home-b_1" {
		t.Fatal("release", err, vols.removed)
	}
}

// A copy layer has no seed beneath it: reset-login and a profile move
// copy the seed's login in.
func TestBotCopyLayer(t *testing.T) {
	ctx := context.Background()
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
	write(t, filepath.Join(h.SeedDir("claude"), ".claude", ".credentials.json"), "seed login")
	m, err := h.PrepareBot(ctx, "claude", "b_2")
	if err != nil || m.Dir != filepath.Join(h.BotHome("b_2"), "home") || !h.BotHomeIsCopy("b_2") {
		t.Fatal(m, err)
	}
	if read(t, filepath.Join(m.Dir, ".claude", ".credentials.json")) != "seed login" {
		t.Fatal("the copy holds the login")
	}
	write(t, filepath.Join(m.Dir, ".claude", ".credentials.json"), "expired")
	write(t, filepath.Join(m.Dir, ".claude", "projects", "t.jsonl"), "transcript")
	write(t, filepath.Join(h.SeedDir("claude"), ".claude", ".credentials.json"), "fresh login")
	got, err := h.ResetBotLogin("claude", "b_2", Agents["claude"])
	if err != nil || !slices.Equal(got, []string{".claude/.credentials.json"}) {
		t.Fatal(got, err)
	}
	if read(t, filepath.Join(m.Dir, ".claude", ".credentials.json")) != "fresh login" || read(t, filepath.Join(m.Dir, ".claude", "projects", "t.jsonl")) != "transcript" {
		t.Fatal("reset-login copies the seed's login in and keeps the rest")
	}
	// A seed without a login: the layer's is removed all the same.
	if err := os.Remove(filepath.Join(h.SeedDir("claude"), ".claude", ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := h.ResetBotLogin("claude", "b_2", Agents["claude"]); err != nil || len(got) != 1 || read(t, filepath.Join(m.Dir, ".claude", ".credentials.json")) != "<missing>" {
		t.Fatal(got, err)
	}

	write(t, filepath.Join(m.Dir, ".claude", ".credentials.json"), "claude login")
	write(t, filepath.Join(h.SeedDir("codex"), ".codex", "auth.json"), "codex login")
	if _, err := h.PrepareBot(ctx, "codex", "b_2"); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(m.Dir, ".claude", ".credentials.json")) != "<missing>" || read(t, filepath.Join(m.Dir, ".codex", "auth.json")) != "codex login" {
		t.Fatal("a move drops the old login and copies the new seed's in")
	}
	files := h.BotFiles("codex", "b_2")
	if err := files.Write(".codex/AGENTS.md", []byte("i")); err != nil || read(t, filepath.Join(m.Dir, ".codex", "AGENTS.md")) != "i" {
		t.Fatal(err)
	}
}

// An overlay layer is folded into a copy once overlays are off, as the
// overlay showed it.
func TestBotLayerFoldsIntoCopy(t *testing.T) {
	ctx := context.Background()
	vols := &fakeVolumes{}
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeAuto, Volumes: vols}
	if !h.OverlayEnabled() {
		t.Skip("overlay homes are Linux-only")
	}
	write(t, filepath.Join(h.SeedDir("claude"), "keep"), "seed")
	write(t, filepath.Join(h.SeedDir("claude"), "replaced"), "seed")
	write(t, filepath.Join(h.SeedDir("claude"), "gone"), "seed")
	write(t, filepath.Join(h.SeedDir("claude"), "dir-then-file", "x"), "seed")
	if _, err := os.Stat(filepath.Join(h.SeedDir("claude"), "file-then-dir")); err != nil {
		write(t, filepath.Join(h.SeedDir("claude"), "file-then-dir"), "seed")
	}
	if _, err := h.PrepareBot(ctx, "claude", "b_3"); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(h.BotHome("b_3"), "upper")
	write(t, filepath.Join(upper, "replaced"), "upper")
	write(t, filepath.Join(upper, "new", "f"), "upper")
	write(t, filepath.Join(upper, "dir-then-file"), "now a file")
	write(t, filepath.Join(upper, "file-then-dir", "y"), "now a dir")
	if err := os.Symlink("keep", filepath.Join(upper, "link")); err != nil {
		t.Fatal(err)
	}
	whiteout := syscall.Mknod(filepath.Join(upper, "gone"), syscall.S_IFCHR, 0) == nil
	if err := syscall.Mkfifo(filepath.Join(upper, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	h.DisableOverlay()
	m, err := h.PrepareBot(ctx, "claude", "b_3")
	if err != nil || !h.BotHomeIsCopy("b_3") {
		t.Fatal(m, err)
	}
	for rel, want := range map[string]string{"keep": "seed", "replaced": "upper", "new/f": "upper", "dir-then-file": "now a file", "file-then-dir/y": "now a dir"} {
		if got := read(t, filepath.Join(m.Dir, rel)); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if l, err := os.Readlink(filepath.Join(m.Dir, "link")); err != nil || l != "keep" {
		t.Fatal("link", l, err)
	}
	if _, err := os.Lstat(filepath.Join(m.Dir, "pipe")); !os.IsNotExist(err) {
		t.Fatal("special files are not folded")
	}
	if whiteout && read(t, filepath.Join(m.Dir, "gone")) != "<missing>" {
		t.Fatal("a whiteout removes the path")
	}
	for _, d := range []string{upper, filepath.Join(h.BotHome("b_3"), "work")} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("%s left behind", d)
		}
	}
}

func TestBotLayerErrors(t *testing.T) {
	ctx := context.Background()

	// The home root is a file: no seed.
	root := t.TempDir()
	write(t, filepath.Join(root, "home"), "")
	h := &Homes{Layout: paths.New(root), Mode: ModeCopy}
	if _, err := h.PrepareBot(ctx, "claude", "b"); err == nil {
		t.Fatal("no seed")
	}
	// The bots directory is a file.
	root = t.TempDir()
	write(t, filepath.Join(root, "bots"), "")
	h = &Homes{Layout: paths.New(root), Mode: ModeCopy}
	if _, err := h.PrepareBot(ctx, "claude", "b"); err == nil {
		t.Fatal("no bot directory")
	}
	// The profile marker cannot be read.
	h = &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
	if err := os.MkdirAll(filepath.Join(h.BotHome("b"), botProfileFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PrepareBot(ctx, "claude", "b"); err == nil {
		t.Fatal("unreadable marker")
	}
	// The old volume cannot be removed on a move, or the new one made.
	h = &Homes{Layout: paths.New(t.TempDir()), Mode: ModeOverlay, Volumes: failingVolumes{remove: errors.New("busy")}}
	if _, err := h.PrepareBot(ctx, "claude", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PrepareBot(ctx, "codex", "b"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatal("volume removal", err)
	}
	if err := h.ReleaseBot(ctx, "b"); err == nil {
		t.Fatal("release with a busy volume")
	}
	// A copy layer, or none, has no volume to remove.
	cp := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy, Volumes: failingVolumes{remove: errors.New("no engine")}}
	if _, err := cp.PrepareBot(ctx, "claude", "c"); err != nil {
		t.Fatal(err)
	}
	if err := cp.ReleaseBot(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if err := cp.ReleaseBot(ctx, "never-ran"); err != nil {
		t.Fatal(err)
	}
	h.Volumes = failingVolumes{create: errors.New("no overlay")}
	if _, err := h.PrepareBot(ctx, "claude", "b2"); err == nil || !strings.Contains(err.Error(), "no overlay") {
		t.Fatal("volume creation", err)
	}
	// The layer of a move holds a credential path that cannot be reset
	// (a directory where the seed has a file is replaced; a file in the
	// way of the seed's directory is not).
	h = &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
	if _, err := h.PrepareBot(ctx, "claude", "b"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(h.SeedDir("codex"), ".codex", "auth.json"), "codex login")
	write(t, filepath.Join(h.BotHome("b"), "home", ".codex"), "a file in the way")
	if _, err := h.PrepareBot(ctx, "codex", "b"); err == nil {
		t.Fatal("reset over a file in the way")
	}
	if os.Geteuid() != 0 {
		// An unreadable layer directory.
		h = &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
		if _, err := h.PrepareBot(ctx, "claude", "b"); err != nil {
			t.Fatal(err)
		}
		locked := filepath.Join(h.BotHome("b"), "home", ".claude")
		write(t, filepath.Join(locked, ".credentials.json"), "x")
		if err := os.Chmod(locked, 0o500); err != nil { //nolint:gosec // a read-only directory is the point
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // restore for TempDir cleanup
		if _, err := h.ResetBotLogin("claude", "b", Agents["claude"]); err == nil {
			t.Fatal("a file that cannot be removed")
		}
		// An overlay layer with an unreadable file cannot be folded.
		h = &Homes{Layout: paths.New(t.TempDir()), Mode: ModeCopy}
		secret := filepath.Join(h.BotHome("b"), "upper", "secret")
		write(t, secret, "")
		if err := os.Chmod(secret, 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := h.PrepareBot(ctx, "claude", "b"); err == nil || !strings.Contains(err.Error(), "fold") {
			t.Fatal("fold", err)
		}
	}
}

func TestFoldUpperErrors(t *testing.T) {
	if err := foldUpper(filepath.Join(t.TempDir(), "none"), t.TempDir()); err != nil {
		t.Fatal("no upper is nothing to fold", err)
	}
	// home's parent is a file: nothing can be folded into it.
	upper := t.TempDir()
	write(t, filepath.Join(upper, "f"), "x")
	parent := filepath.Join(t.TempDir(), "file")
	write(t, parent, "")
	if err := foldUpper(upper, filepath.Join(parent, "home")); err == nil {
		t.Fatal("fold into a file")
	}
	if os.Geteuid() != 0 {
		locked := t.TempDir()
		write(t, filepath.Join(locked, "secret"), "")
		if err := os.Chmod(filepath.Join(locked, "secret"), 0o000); err != nil {
			t.Fatal(err)
		}
		if err := foldUpper(locked, t.TempDir()); err == nil {
			t.Fatal("unreadable upper file")
		}
	}
}

// A session layer's upper directory cannot be made.
func TestOverlayLayerError(t *testing.T) {
	h := &Homes{Layout: paths.New(t.TempDir()), Mode: ModeOverlay, Volumes: &fakeVolumes{}}
	write(t, filepath.Join(h.sessionDir("claude", "S"), "upper"), "a file")
	if _, err := h.Prepare(context.Background(), "claude", "S"); err == nil {
		t.Fatal("upper is a file")
	}
}

func TestAgentCredentials(t *testing.T) {
	c := Agents["claude"].Credentials()
	if !slices.Equal(c, []string{".claude/.credentials.json"}) {
		t.Fatal(c)
	}
	c[0] = "changed"
	if Agents["claude"].Credentials()[0] != ".claude/.credentials.json" {
		t.Fatal("Credentials returns a copy")
	}
	if len(Agents[""].Credentials()) != 0 || len(allCredentials()) != 4 {
		t.Fatal(allCredentials())
	}
}

func TestBotCommand(t *testing.T) {
	cl, cx, gm := Agents["claude"], Agents["codex"], Agents["gemini"]
	if !cl.CanBot() || !cx.CanBot() || gm.CanBot() {
		t.Fatal("bot modes")
	}
	if _, err := gm.BotCommand(ChatTurn{}); !errors.Is(err, ErrNoBot) {
		t.Fatal(err)
	}
	for _, c := range []struct {
		a    Agent
		turn ChatTurn
		want string
	}{
		{cl, ChatTurn{NewID: "n"}, "claude -p --output-format stream-json --verbose --include-partial-messages --permission-mode bypassPermissions --session-id n"},
		{cl, ChatTurn{ConversationID: "c", NewID: "n"}, "claude -p --output-format stream-json --verbose --include-partial-messages --permission-mode bypassPermissions --resume c"},
		{cl, ChatTurn{}, "claude -p --output-format stream-json --verbose --include-partial-messages --permission-mode bypassPermissions"},
		{cx, ChatTurn{}, `codex exec --json --skip-git-repo-check --sandbox danger-full-access -c approval_policy="never" -`},
		{cx, ChatTurn{ConversationID: "c"}, `codex exec resume c --json --skip-git-repo-check --sandbox danger-full-access -c approval_policy="never" -`},
	} {
		got, err := c.a.BotCommand(c.turn)
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%s %+v: %v %q", c.a.Name, c.turn, err, strings.Join(got, " "))
		}
	}
}
