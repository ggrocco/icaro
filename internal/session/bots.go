package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"icaro/internal/creds"
	"icaro/internal/store"
)

// Bot sessions (ADR 0051). A bot runs in one session of kind bot: a
// long-lived container under the bot's profile, idle between turns and
// stopped after bots.idle_timeout without one. The session row is kept
// and started again by the next delivery. What the bot keeps lives in its
// directory, ~/.icaro/bots/<id>, never in the row or the container: the
// home layer (kept across stops, unlike a session's) and the workspace,
// mounted at /workspace.

// ErrBotStopping reports a turn refused because the bot's container is
// being stopped after its idle timeout; EnsureBot starts it again.
var ErrBotStopping = errors.New("the bot's container is stopping after its idle timeout; start it again")

// DefaultBotIdleTimeout applies when bots.idle_timeout is not set.
const DefaultBotIdleTimeout = 15 * time.Minute

// botIDRe is the shape of a bot id (store.CreateBot); anything else never
// names a directory.
var botIDRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// BotMaxActive is the cap on running bot sessions, separate from the
// agent and assistant caps.
func (m *Manager) BotMaxActive() int { return max(m.o.Config.Bots.MaxActive, 1) }

// DefaultBotMaxThreads applies when bots.max_threads is not set.
const DefaultBotMaxThreads = 2

// BotMaxThreads is how many turns one bot runs at once, each in its own
// thread (ADR 0052).
func (m *Manager) BotMaxThreads() int {
	if n := m.o.Config.Bots.MaxThreads; n > 0 {
		return n
	}
	return DefaultBotMaxThreads
}

// BotIdleTimeout is how long a bot's container idles before it stops.
func (m *Manager) BotIdleTimeout() time.Duration {
	if d := m.o.Config.Bots.IdleTimeout; d > 0 {
		return d
	}
	return DefaultBotIdleTimeout
}

// EnsureBot returns the running session of a bot, starting its container
// when it is not running: it creates the bot's session on first use and
// queues it again after a stop. Over bots.max_active it waits as queued,
// and while a login of its profile runs it does not start.
func (m *Manager) EnsureBot(ctx context.Context, botID string) (*Session, error) {
	bot, prof, err := m.runnableBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, pingTimeout)
	err = m.o.Engine.Ping(pctx)
	cancel()
	if err != nil {
		return nil, &ErrUnavailable{Msg: "docker is not reachable, so the bot cannot start: " + err.Error()}
	}
	if _, err := m.botWorkspace(bot.ID); err != nil {
		return nil, err
	}
	// A few rounds absorb a concurrent EnsureBot or stop moving the row.
	for range 3 {
		row, err := m.botRow(ctx, bot.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			row = &store.SessionRow{ID: store.NewID(), Kind: KindBot, Profile: prof, BotID: bot.ID, Status: StatusQueued}
			if err := m.o.Store.CreateSession(ctx, row); errors.Is(err, store.ErrConflict) {
				continue // created meanwhile
			} else if err != nil {
				return nil, err
			}
		case err != nil:
			return nil, err
		case row.Status == StatusRunning:
			return toSession(row), nil
		case row.Status == StatusQueued || row.Status == StatusCreating:
		default: // stopped, orphaned, error: queue it again
			if row.ContainerID != "" {
				_ = m.o.Engine.RemoveContainer(ctx, row.ContainerID)
				row.ContainerID = ""
			}
			from := row.Status
			row.Profile, row.Status, row.Error = prof, StatusQueued, ""
			if ok, err := m.o.Store.UpdateSessionIf(ctx, row, from); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
		}
		if err := m.requestStart(ctx); err != nil {
			return nil, err
		}
		settled, err := m.waitSettled(ctx, row.ID, 5*time.Minute)
		if err != nil {
			return nil, err
		}
		return toSession(settled), nil
	}
	return nil, &ErrBusy{Msg: "bot " + bot.Name + "'s session keeps changing; try again"}
}

// runnableBot returns a bot that may run, and its profile.
func (m *Manager) runnableBot(ctx context.Context, botID string) (*store.BotRow, string, error) {
	bot, err := m.o.Store.GetBot(ctx, botID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", invalid("unknown bot %q", botID)
	}
	if err != nil {
		return nil, "", err
	}
	if bot.Status != store.BotActive {
		return nil, "", invalid("bot %s is %s", bot.Name, bot.Status)
	}
	prof, ok := m.o.Config.Profiles[bot.Profile]
	switch {
	case !ok:
		return nil, "", invalid("bot %s: unknown profile %q", bot.Name, bot.Profile)
	case !slices.Contains(m.o.Config.Bots.Profiles, bot.Profile):
		return nil, "", invalid("bot %s: profile %q is not in bots.profiles", bot.Name, bot.Profile)
	case prof.HasDesktop():
		return nil, "", invalid("bot %s: profile %q has a desktop; a bot's browser is its computer", bot.Name, bot.Profile)
	}
	if agent, err := creds.LookupAgent(prof.Agent); err != nil || !agent.CanBot() {
		return nil, "", invalid("bot %s: profile %q cannot run bot turns: %v", bot.Name, bot.Profile, creds.ErrNoBot)
	}
	return bot, bot.Profile, nil
}

// botRow returns the session of a bot, waiting for an idle stop of it to
// finish first.
func (m *Manager) botRow(ctx context.Context, botID string) (*store.SessionRow, error) {
	rows, err := m.o.Store.ListSessions(ctx, store.SessionFilter{BotID: botID})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, store.ErrNotFound
	}
	if err := m.awaitIdleStop(ctx, rows[0].ID); err != nil {
		return nil, err
	}
	return m.o.Store.GetSession(ctx, rows[0].ID)
}

// BotSession returns a bot's session, or ErrNotFound when it has none.
func (m *Manager) BotSession(ctx context.Context, botID string) (*Session, error) {
	rows, err := m.o.Store.ListSessions(ctx, store.SessionFilter{BotID: botID})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	return toSession(rows[0]), nil
}

// StopBot stops a bot's container, if it runs; its home layer and
// workspace stay. A bot without a session is already stopped.
func (m *Manager) StopBot(ctx context.Context, botID string) error {
	rows, err := m.o.Store.ListSessions(ctx, store.SessionFilter{BotID: botID})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Status == StatusStopped {
			continue
		}
		if _, err := m.Stop(ctx, r.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// RemoveBot removes a bot's session, its home layer and its directory:
// workspace, transcripts and all.
func (m *Manager) RemoveBot(ctx context.Context, botID string) error {
	if !botIDRe.MatchString(botID) {
		return invalid("%q is not a bot id", botID)
	}
	rows, err := m.o.Store.ListSessions(ctx, store.SessionFilter{BotID: botID})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := m.Remove(ctx, r.ID, false); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if err := m.o.Homes.ReleaseBot(ctx, botID); err != nil {
		return err
	}
	return os.RemoveAll(m.layout.Bot(botID))
}

// ResetBotLogin stops a bot and removes its agent's credential files
// from its home layer, so the profile's current login applies at its
// next start (ADR 0051). It holds the bot meanwhile, so nothing starts it
// while its layer changes, and returns the files it changed.
func (m *Manager) ResetBotLogin(ctx context.Context, botID string) ([]string, error) {
	bot, err := m.o.Store.GetBot(ctx, botID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid("unknown bot %q", botID)
	}
	if err != nil {
		return nil, err
	}
	agent, err := creds.LookupAgent(m.o.Config.Profiles[bot.Profile].Agent)
	if err != nil {
		return nil, invalid("bot %s: %v", bot.Name, err)
	}
	m.holdBot(bot.ID, 1)
	defer m.holdBot(bot.ID, -1)
	if err := m.StopBot(ctx, bot.ID); err != nil {
		return nil, err
	}
	changed, err := m.o.Homes.ResetBotLogin(bot.Profile, bot.ID, agent)
	m.chownForContainer(m.o.Homes.BotHome(bot.ID))
	return changed, err
}

// holdBot adds delta to a bot's holds; a held bot does not start. The
// last release starts what waited.
func (m *Manager) holdBot(botID string, delta int) {
	m.botHolds.do(func(h map[string]int) {
		if h[botID] += delta; h[botID] <= 0 {
			delete(h, botID)
		}
	})
	if delta < 0 {
		m.nudge()
	}
}

func (m *Manager) botHeld(botID string) bool {
	held := false
	m.botHolds.do(func(h map[string]int) { held = h[botID] > 0 })
	return held
}

// botWorkspace makes a bot's workspace and returns it. It is a plain
// directory in the bot's directory, never a link, so its bind mount
// cannot be pointed elsewhere on the host.
func (m *Manager) botWorkspace(botID string) (string, error) {
	if !botIDRe.MatchString(botID) {
		return "", invalid("%q is not a bot id", botID)
	}
	dir := m.botWorkspaceDir(botID)
	_, statErr := os.Lstat(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("bot workspace %s is not a directory", dir)
	}
	if errors.Is(statErr, os.ErrNotExist) {
		m.chownForContainer(dir)
	}
	return dir, nil
}

func (m *Manager) botWorkspaceDir(botID string) string {
	return filepath.Join(m.layout.Bot(botID), "workspace")
}

// ErrFileTooLarge reports a workspace file over the read cap.
var ErrFileTooLarge = errors.New("file is larger than the read limit")

// ReadBotFile reads rel from a bot's workspace on the host. The bot's
// container writes that tree, so the read is confined to it (os.Root
// refuses links and paths that leave it), does not block on a FIFO the
// bot left there, reads only a regular file, and stops at limit bytes.
func (m *Manager) ReadBotFile(botID, rel string, limit int64) ([]byte, error) {
	if !botIDRe.MatchString(botID) {
		return nil, invalid("%q is not a bot id", botID)
	}
	root, err := os.OpenRoot(m.botWorkspaceDir(botID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(filepath.FromSlash(rel), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, invalid("%s is not a regular file", rel)
	}
	// Read one byte past the cap, so a file that grows while read is
	// caught too.
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s: %w (%d bytes)", rel, ErrFileTooLarge, limit)
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// botName is the ICARO_BOT of a session: the bot's name, or "" outside
// a bot session.
func botName(b *store.BotRow) string {
	if b == nil {
		return ""
	}
	return b.Name
}

// preambleMarkers delimit the Ícaro block of an instructions file; a
// bot's text must not end that block early.
var preambleMarkers = strings.NewReplacer("<!-- icaro:preamble -->", "", "<!-- /icaro:preamble -->", "")

// botPreamble is a bot's system prompt, written into its home layer's
// instructions file at each start: who it is, then its instructions.
func botPreamble(b *store.BotRow) string {
	name := b.Name
	if b.DisplayName != "" {
		name = b.DisplayName + " (" + b.Name + ")"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "You are %s, a bot in Ícaro.", name)
	if b.Description != "" {
		sb.WriteString(" " + b.Description)
	}
	sb.WriteString(" Your working files are in /workspace. They, and your home directory, are kept between your turns and restarts.")
	if b.Instructions != "" {
		sb.WriteString("\n\n" + b.Instructions)
	}
	return preambleMarkers.Replace(sb.String())
}

// botActivity is what the manager knows of a bot session's turns.
type botActivity struct {
	turns int       // running now
	last  time.Time // the last start or turn end
	// stopping is closed when an idle stop that claimed the session ends;
	// nil while none runs.
	stopping chan struct{}
}

// touchBot restarts a bot session's idle clock.
func (m *Manager) touchBot(id string) {
	m.botTurns.do(func(a map[string]*botActivity) {
		if a[id] == nil {
			a[id] = &botActivity{}
		}
		a[id].last = time.Now()
	})
}

// beginBotTurn counts a turn in, unless an idle stop claimed the session
// or bots.max_threads turns run already.
func (m *Manager) beginBotTurn(id string) error {
	limit := m.BotMaxThreads()
	var err error
	m.botTurns.do(func(a map[string]*botActivity) {
		if a[id] == nil {
			a[id] = &botActivity{last: time.Now()}
		}
		switch act := a[id]; {
		case act.stopping != nil:
			err = ErrBotStopping
		case act.turns >= limit:
			err = &ErrBusy{Msg: fmt.Sprintf("the bot runs %d turns already (bots.max_threads)", act.turns)}
		default:
			act.turns++
		}
	})
	return err
}

// endBotTurn counts a turn out and restarts the idle clock.
func (m *Manager) endBotTurn(id string) {
	m.botTurns.do(func(a map[string]*botActivity) {
		if act := a[id]; act != nil {
			act.turns--
			act.last = time.Now()
		}
	})
}

// claimIdle claims a running bot session for an idle stop when no turn
// runs and none ended within timeout. A session the manager has not seen
// yet starts its clock now.
func (m *Manager) claimIdle(id string, timeout time.Duration) chan struct{} {
	var ch chan struct{}
	m.botTurns.do(func(a map[string]*botActivity) {
		act := a[id]
		switch {
		case act == nil:
			a[id] = &botActivity{last: time.Now()}
		case act.turns == 0 && act.stopping == nil && time.Since(act.last) >= timeout:
			act.stopping = make(chan struct{})
			ch = act.stopping
		}
	})
	return ch
}

// idleStop stops a bot session claimed by claimIdle.
func (m *Manager) idleStop(ctx context.Context, id string, done chan struct{}) {
	if _, err := m.Stop(ctx, id); err != nil {
		m.o.Log.Warn("stop idle bot", "session", id, "err", err)
	} else {
		m.o.Log.Info("bot stopped after its idle timeout", "session", id)
	}
	m.botTurns.do(func(a map[string]*botActivity) { delete(a, id) })
	close(done)
}

// awaitIdleStop waits for an idle stop of the session, if one runs.
func (m *Manager) awaitIdleStop(ctx context.Context, id string) error {
	var ch chan struct{}
	m.botTurns.do(func(a map[string]*botActivity) {
		if act := a[id]; act != nil {
			ch = act.stopping
		}
	})
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retireBot stops a bot session whose container cannot be re-attached.
// A bot keeps nothing in its container, so there is nothing for doctor to
// recover, as there is for an orphaned session: its next delivery starts
// it again.
func (m *Manager) retireBot(ctx context.Context, row *store.SessionRow, reason string) {
	m.o.Log.Warn("bot session stopped", "session", row.ID, "bot", row.BotID, "reason", reason)
	if _, err := m.Stop(ctx, row.ID); err != nil {
		m.o.Log.Warn("stop bot session", "session", row.ID, "err", err)
		return
	}
	// Say why, unless the session moved on meanwhile.
	if cur, err := m.o.Store.GetSession(ctx, row.ID); err == nil && cur.Status == StatusStopped {
		cur.Error = reason
		_, _ = m.o.Store.UpdateSessionIf(ctx, cur, StatusStopped)
	}
}
