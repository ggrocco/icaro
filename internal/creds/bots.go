package creds

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"icaro/internal/container"
)

// Bot home layers (ADR 0051). A bot's home is made as a session's layer
// is (ADR 0012): an overlay over the profile's seed on Linux, a copy
// elsewhere. Unlike a session's, it is kept when the bot's container
// stops, so the CLIs' transcripts and conversation ids survive restarts
// and upgrades. It lives in ~/.icaro/bots/<id>/home.

// LabelBot marks a bot's home volume with the bot's id.
const LabelBot = "icaro.bot"

// BotVolumeName is the overlay volume of a bot's home layer.
func BotVolumeName(botID string) string { return "icaro-bot-home-" + strings.ToLower(botID) }

// BotHome is the directory that holds a bot's home layer.
func (h *Homes) BotHome(botID string) string { return filepath.Join(h.Layout.Bot(botID), "home") }

// botProfileFile records, in a bot's home directory, the profile whose
// seed its layer was made over.
const botProfileFile = "profile"

// PrepareBot returns the home mount of a bot, making its layer on first
// use and reusing it afterwards. A layer made over another profile's seed
// loses the credential files of every agent in the catalog first, so no
// login crosses profiles, and its overlay is pointed at the new seed.
// Call it only while no container of the bot runs.
func (h *Homes) PrepareBot(ctx context.Context, profile, botID string) (container.HomeMount, error) {
	seed, err := h.EnsureSeed(profile)
	if err != nil {
		return container.HomeMount{}, err
	}
	dir := h.BotHome(botID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return container.HomeMount{}, err
	}
	marker := filepath.Join(dir, botProfileFile)
	prev, err := os.ReadFile(marker) //nolint:gosec // a daemon-owned file under ~/.icaro
	moved := err == nil && string(prev) != profile
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return container.HomeMount{}, err
	}
	if moved {
		// The volume names the old seed as its lower layer.
		if err := h.RemoveBotVolume(ctx, botID); err != nil {
			return container.HomeMount{}, err
		}
	}
	mount, err := h.prepareLayer(ctx, dir, seed, BotVolumeName(botID), map[string]string{LabelHome: profile, LabelBot: botID})
	if err != nil {
		return container.HomeMount{}, err
	}
	if moved {
		if _, err := resetCredentials(dir, seed, allCredentials()); err != nil {
			return container.HomeMount{}, err
		}
	}
	if err := os.WriteFile(marker, []byte(profile), 0o600); err != nil {
		return container.HomeMount{}, err
	}
	return mount, nil
}

// BotFiles adapts a bot's home layer to HomeFiles. Call it after
// PrepareBot.
func (h *Homes) BotFiles(profile, botID string) HomeFiles {
	return layerFiles{layer: layerOf(h.BotHome(botID)), seed: h.SeedDir(profile)}
}

type layerFiles struct{ layer, seed string }

// A bot's layer is written by its agent as a session's is, so it is read
// and written as Homes.Read and Homes.Write do.
func (f layerFiles) Read(rel string) ([]byte, bool, error) {
	return readLayer("bot home", f.layer, f.seed, rel)
}
func (f layerFiles) Write(rel string, data []byte) error {
	return writeLayer("bot home", f.layer, rel, data)
}

// BotHomeIsCopy reports whether a bot's layer is a copy of the seed
// rather than an overlay over it.
func (h *Homes) BotHomeIsCopy(botID string) bool {
	_, err := os.Stat(filepath.Join(h.BotHome(botID), "home"))
	return err == nil
}

// ResetBotLogin removes agent's credential files from a bot's layer, so
// the profile seed's login shows through an overlay, or is copied into a
// copy. Transcripts and everything else stay. It returns the files it
// changed. Call it only while no container of the bot runs.
func (h *Homes) ResetBotLogin(profile, botID string, agent Agent) ([]string, error) {
	return resetCredentials(h.BotHome(botID), h.SeedDir(profile), agent.credentials)
}

// RemoveBotVolume removes a bot's overlay volume and keeps its layer,
// e.g. when this engine cannot mount overlays: the next PrepareBot folds
// the layer into a copy.
func (h *Homes) RemoveBotVolume(ctx context.Context, botID string) error {
	if h.Volumes == nil {
		return nil
	}
	return h.Volumes.RemoveVolume(ctx, BotVolumeName(botID))
}

// ReleaseBot removes a bot's home layer and, when the layer is an
// overlay, its volume; a bot that never ran needs no engine to go.
func (h *Homes) ReleaseBot(ctx context.Context, botID string) error {
	if _, err := os.Stat(filepath.Join(h.BotHome(botID), "upper")); err == nil {
		if err := h.RemoveBotVolume(ctx, botID); err != nil {
			return err
		}
	}
	return os.RemoveAll(h.BotHome(botID))
}

// allCredentials lists the credential files of every agent in the
// catalog.
func allCredentials() []string {
	var out []string
	for _, a := range Agents {
		out = append(out, a.credentials...)
	}
	return out
}

// resetCredentials removes files (paths relative to the home) from the
// layer in dir. A copy has no seed beneath it, so the seed's file, when
// there is one, is copied in instead. It returns the files it changed.
func resetCredentials(dir, seed string, files []string) ([]string, error) {
	layer := layerOf(dir)
	isCopy := filepath.Base(layer) == "home"
	var changed []string
	for _, rel := range files {
		p := filepath.Join(layer, rel)
		_, err := os.Lstat(p)
		hit := err == nil
		if err := os.RemoveAll(p); err != nil {
			return changed, err
		}
		if isCopy {
			src := filepath.Join(seed, rel)
			if fi, err := os.Lstat(src); err == nil && fi.Mode().IsRegular() {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					return changed, err
				}
				if err := copyFile(src, p, fi.Mode().Perm()); err != nil {
					return changed, err
				}
				hit = true
			}
		}
		if hit {
			changed = append(changed, rel)
		}
	}
	return changed, nil
}

// foldUpper merges an overlay's upper layer into home, a copy of the seed
// it was over, as the overlay showed them: upper's files replace home's,
// and a whiteout (a character device) removes the path. A missing upper
// is nothing to fold; upper is removed afterwards. Both trees are
// daemon-owned and no container runs on them.
func foldUpper(upper, home string) error {
	if _, err := os.Lstat(upper); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	err := filepath.WalkDir(upper, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(upper, p)
		target := filepath.Join(home, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			if fi, err := os.Lstat(target); err == nil && !fi.IsDir() {
				if err := os.Remove(target); err != nil {
					return err
				}
			}
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p) //nolint:gosec // see foldUpper
			if err != nil {
				return err
			}
			return os.Symlink(link, target) //nolint:gosec // see foldUpper
		case info.Mode().IsRegular():
			return copyFile(p, target, info.Mode().Perm())
		}
		return nil // a whiteout (or another special file): the path stays removed
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(upper)
}

// copyFile copies one regular file of a daemon-owned tree.
func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src) //nolint:gosec // daemon-owned trees under ~/.icaro
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm) //nolint:gosec // see above
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// ErrNoBot reports an agent that cannot run bot turns.
var ErrNoBot = errors.New("this profile's agent cannot run bot turns (bots support claude and codex)")

// BotCommand returns the command of one bot turn (ADR 0051). A bot works
// unattended with all of its agent's tools, as an agent step does (the
// container is the sandbox), and continues its thread's conversation by
// the CLI's own id, as an assistant turn does. The message goes in on
// stdin.
func (a Agent) BotCommand(t ChatTurn) ([]string, error) {
	if a.bot == nil {
		return nil, ErrNoBot
	}
	return a.bot(t), nil
}

// CanBot reports whether the agent can run bot turns.
func (a Agent) CanBot() bool { return a.bot != nil }

// botClaude is `claude -p` with the stream-json output the assistant
// parses, without its tool limits. Its flags are modeled on Claude
// Code's documented headless mode; spike S11 pins them per CLI version.
func botClaude(t ChatTurn) []string {
	cmd := []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-mode", "bypassPermissions"}
	if t.ConversationID != "" {
		return append(cmd, "--resume", t.ConversationID)
	}
	if t.NewID != "" {
		return append(cmd, "--session-id", t.NewID)
	}
	return cmd
}

// botCodex is `codex exec --json` with no approvals and no inner sandbox,
// resuming with `exec resume`; the prompt is on stdin ("-"). Modeled on
// Codex's documented exec mode; spike S11 pins it.
func botCodex(t ChatTurn) []string {
	cmd := []string{"codex", "exec"}
	if t.ConversationID != "" {
		cmd = append(cmd, "resume", t.ConversationID)
	}
	return append(cmd, "--json", "--skip-git-repo-check", "--sandbox", "danger-full-access", "-c", `approval_policy="never"`, "-")
}
