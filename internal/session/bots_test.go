package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/safefile"
	"icaro/internal/store"
)

// newBotEnv is a manager whose bots may run under claude and codex, at
// most maxBots at once.
func newBotEnv(t *testing.T, maxBots int, mods ...func(*Options)) (*env, *fakeExecer) {
	t.Helper()
	fx := &fakeExecer{execs: make(chan docker.ExecOptions, 10)}
	e := newQuietEnv(t, 8, append([]func(*Options){func(o *Options) {
		o.Config.Bots.Profiles = []string{"claude", "codex"}
		o.Config.Bots.MaxActive = maxBots
		o.Execer = fx
	}}, mods...)...)
	return e, fx
}

func (e *env) bot(t *testing.T, name string, mod ...func(*store.BotRow)) *store.BotRow {
	t.Helper()
	b := &store.BotRow{Name: name, Profile: "claude", Status: store.BotActive, Instructions: "Answer in haiku."}
	for _, f := range mod {
		f(b)
	}
	if err := e.st.CreateBot(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *env) ensureBot(t *testing.T, id string) *Session {
	t.Helper()
	s, err := e.m.EnsureBot(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mountOf(spec docker.Spec, target string) string {
	for _, mt := range spec.HostConfig.Mounts {
		if mt.Target == target {
			return mt.Source
		}
	}
	return ""
}

// A bot runs in one long-lived session over its own home layer and
// workspace; a stop keeps both, and the next start reuses the session.
func TestEnsureBot(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	seed, _ := e.m.o.Homes.EnsureSeed("claude")
	if err := os.MkdirAll(filepath.Join(seed, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".claude", ".credentials.json"), []byte("login"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := e.bot(t, "helper", func(b *store.BotRow) { b.DisplayName, b.Description = "Helper", "Answers questions." })
	s := e.ensureBot(t, b.ID)
	if s.Kind != KindBot || s.BotID != b.ID || s.Status != StatusRunning || s.WorktreePath != "" || s.ProjectID != "" || s.Profile != "claude" {
		t.Fatalf("%+v", s)
	}
	spec := e.eng.spec(s.ContainerID)
	ws := filepath.Join(e.cfg.Layout().Bot(b.ID), "workspace")
	if mountOf(spec, container.WorkspacePath) != ws || mountOf(spec, container.HomePath) != filepath.Join(e.cfg.Layout().Bot(b.ID), "home", "home") {
		t.Fatalf("mounts %+v", spec.HostConfig.Mounts)
	}
	if fi, err := os.Stat(ws); err != nil || !fi.IsDir() {
		t.Fatal(err)
	}
	if !contains(spec.Env, "ICARO_BOT=helper") || spec.Labels[container.LabelKind] != KindBot {
		t.Fatalf("spec %+v %+v", spec.Env, spec.Labels)
	}
	for _, mt := range spec.HostConfig.Mounts {
		if strings.Contains(mt.Source, ".git") {
			t.Fatalf("a bot gets no git mounts: %+v", mt)
		}
	}
	files := e.m.o.Homes.BotFiles("claude", b.ID)
	md, ok, err := files.Read(".claude/CLAUDE.md")
	if err != nil || !ok || !strings.Contains(string(md), "You are Helper (helper), a bot in Ícaro. Answers questions.") || !strings.Contains(string(md), "Answer in haiku.") {
		t.Fatalf("instructions %q %v %v", md, ok, err)
	}
	if login, _, _ := files.Read(".claude/.credentials.json"); string(login) != "login" {
		t.Fatal("the layer is made over the profile's seed")
	}

	// Ensured again while running: the same container.
	if again := e.ensureBot(t, b.ID); again.ID != s.ID || again.ContainerID != s.ContainerID {
		t.Fatalf("%+v", again)
	}
	if got, err := e.m.BotSession(ctx, b.ID); err != nil || got.ID != s.ID {
		t.Fatal(got, err)
	}
	if _, err := e.m.BotSession(ctx, "b_none"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// The bot's state survives a stop; the session starts again.
	if err := files.Write(".claude/projects/t.jsonl", []byte("transcript")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.md"), []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.StopBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.waitStatus(t, s.ID, StatusStopped); got.ContainerID != "" || e.state(s.ContainerID).Exists {
		t.Fatalf("stopped %+v", got)
	}
	if err := e.m.StopBot(ctx, b.ID); err != nil {
		t.Fatal("stopping a stopped bot", err)
	}
	b.Instructions = "Answer in limericks."
	if err := e.st.UpdateBot(ctx, b); err != nil {
		t.Fatal(err)
	}
	re := e.ensureBot(t, b.ID)
	if re.ID != s.ID || re.Status != StatusRunning || re.ContainerID == s.ContainerID {
		t.Fatalf("%+v", re)
	}
	if tr, _, _ := files.Read(".claude/projects/t.jsonl"); string(tr) != "transcript" {
		t.Fatal("transcripts survive a stop")
	}
	if n, _ := os.ReadFile(filepath.Join(ws, "notes.md")); string(n) != "notes" {
		t.Fatal("the workspace survives a stop")
	}
	if md, _, _ := files.Read(".claude/CLAUDE.md"); !strings.Contains(string(md), "limericks") || strings.Contains(string(md), "haiku") {
		t.Fatalf("instructions apply at the next start: %q", md)
	}

	// A session start of a bot session goes through EnsureBot.
	if _, err := e.m.Stop(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := e.m.Start(ctx, s.ID); err != nil || got.Status != StatusRunning {
		t.Fatal(got, err)
	}
	if err := e.st.SetBotStatus(ctx, b.ID, store.BotPaused, store.BotActive); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Stop(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Start(ctx, s.ID); !isInvalid(err) {
		t.Fatalf("a paused bot does not start: %v", err)
	}
	if n, _ := e.st.CountSessions(ctx, KindAgent, StatusRunning); n != 0 {
		t.Fatalf("bots are not agent sessions: %d", n)
	}
}

// At most bots.max_active bot containers run; bots and agent sessions
// do not take each other's slots.
func TestBotCap(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 1, func(o *Options) { o.MaxActive = 1 })
	ctx := context.Background()
	a, b := e.bot(t, "a"), e.bot(t, "b")
	first := e.ensureBot(t, a.ID)
	second := e.ensureBot(t, b.ID)
	if first.Status != StatusRunning || second.Status != StatusQueued {
		t.Fatalf("%s %s", first.Status, second.Status)
	}
	// A queued bot ensured again stays queued.
	if again := e.ensureBot(t, b.ID); again.ID != second.ID || again.Status != StatusQueued {
		t.Fatalf("%+v", again)
	}
	e.create(t, "agent") // sessions.max_active is 1 and free
	if err := e.m.StopBot(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	e.waitStatus(t, second.ID, StatusRunning)
}

// A login rewrites the profile's seed: the profile's bots wait queued
// until it ends, and a running bot over an overlay refuses the login.
func TestBotWaitsForLogin(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2, func(o *Options) {
		o.Homes = &creds.Homes{Layout: o.Config.Layout(), Mode: creds.ModeOverlay, Volumes: fakeVolumes{}}
	})
	ctx := context.Background()
	b := e.bot(t, "b")
	if err := e.m.BeginLogin(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	s := e.ensureBot(t, b.ID)
	if s.Status != StatusQueued {
		t.Fatalf("started during a login: %s", s.Status)
	}
	e.m.EndLogin("claude")
	e.waitStatus(t, s.ID, StatusRunning)
	var busy *ErrBusy
	if err := e.m.CheckLogin(ctx, "claude", false); !errors.As(err, &busy) {
		t.Fatal("a login ran under a running bot's overlay", err)
	}
}

func TestEnsureBotRefusals(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	e.cfg.Profiles["desk"] = config.ProfileConfig{Agent: "claude", Egress: []string{}, Desktop: &config.DesktopConfig{Enabled: true}}
	e.cfg.Bots.Profiles = append(e.cfg.Bots.Profiles, "shell", "desk", "ghost")
	for name, mod := range map[string]func(*store.BotRow){
		"paused":   func(b *store.BotRow) { b.Status = store.BotPaused },
		"unlisted": func(b *store.BotRow) { b.Profile = "gemini" },
		"unknown":  func(b *store.BotRow) { b.Profile = "ghost" },
		"shell":    func(b *store.BotRow) { b.Profile = "shell" },
		"desktop":  func(b *store.BotRow) { b.Profile = "desk" },
	} {
		b := e.bot(t, name, mod)
		if _, err := e.m.EnsureBot(ctx, b.ID); !isInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.m.EnsureBot(ctx, "b_none"); !isInvalid(err) {
		t.Fatal(err)
	}
	ok := e.bot(t, "ok")
	e.eng.fail("ping", errBoom)
	var un *ErrUnavailable
	if _, err := e.m.EnsureBot(ctx, ok.ID); !errors.As(err, &un) {
		t.Fatal(err)
	}
	e.eng.fail("ping", nil)
	for _, id := range []string{"../x", "", "B_UPPER"} {
		if _, err := e.m.botWorkspace(id); !isInvalid(err) {
			t.Errorf("%q: %v", id, err)
		}
		if err := e.m.RemoveBot(ctx, id); !isInvalid(err) {
			t.Errorf("%q: %v", id, err)
		}
		if _, err := e.m.ReadBotFile(id, "f", 10); !isInvalid(err) {
			t.Errorf("%q: %v", id, err)
		}
	}
	// A workspace that is not a directory is refused.
	odd := e.bot(t, "odd")
	if err := os.MkdirAll(e.cfg.Layout().Bot(odd.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(e.cfg.Layout().Bot(odd.ID), "workspace")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.EnsureBot(ctx, odd.ID); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a linked workspace: %v", err)
	}
}

// A bot is stopped after bots.idle_timeout without a turn, never during
// one; the next EnsureBot waits for the stop and starts it again.
func TestBotIdleStop(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	e, fx := newBotEnv(t, 2, func(o *Options) { o.Config.Bots.IdleTimeout = time.Millisecond })
	fx.run = func(o docker.ExecOptions, _, _ io.Writer) (int, error) {
		if slices.Contains(o.Cmd, "block") {
			<-release
		}
		return 0, nil
	}
	ctx := context.Background()
	b := e.bot(t, "idle")
	s := e.ensureBot(t, b.ID)

	// A running turn keeps the bot up.
	turn := make(chan error, 1)
	go func() {
		_, err := e.m.RunTurn(ctx, s.ID, TurnRequest{ID: "t1", Cmd: []string{"claude", "block"}}, io.Discard)
		turn <- err
	}()
	<-fx.execs
	time.Sleep(5 * time.Millisecond)
	e.m.probe(ctx)
	if got, _ := e.m.Get(ctx, s.ID); got.Status != StatusRunning {
		t.Fatalf("stopped mid-turn: %+v", got)
	}
	close(release)
	if err := <-turn; err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	e.m.probe(ctx)
	e.waitStatus(t, s.ID, StatusStopped)

	// While an idle stop runs, turns are refused and EnsureBot waits.
	s = e.ensureBot(t, b.ID)
	done := e.m.claimIdle(s.ID, 0)
	if done == nil {
		t.Fatal("an idle session is claimed")
	}
	if e.m.claimIdle(s.ID, 0) != nil {
		t.Fatal("claimed twice")
	}
	if _, err := e.m.RunTurn(ctx, s.ID, TurnRequest{ID: "t2", Cmd: []string{"claude"}}, io.Discard); !errors.Is(err, ErrBotStopping) {
		t.Fatal(err)
	}
	type result struct {
		s   *Session
		err error
	}
	ensured := make(chan result, 1)
	go func() {
		got, err := e.m.EnsureBot(ctx, b.ID)
		ensured <- result{got, err}
	}()
	select {
	case got := <-ensured:
		t.Fatalf("EnsureBot did not wait for the stop: %+v", got)
	case <-time.After(20 * time.Millisecond):
	}
	e.m.idleStop(ctx, s.ID, done)
	if got := <-ensured; got.err != nil || got.s.Status != StatusRunning || got.s.ContainerID == s.ContainerID {
		t.Fatalf("%+v", got)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	done = e.m.claimIdle(s.ID, 0)
	if err := e.m.awaitIdleStop(cctx, s.ID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	tctx, tcancel := context.WithTimeout(ctx, 30*time.Millisecond)
	if _, err := e.m.botRow(tctx, b.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	tcancel()
	if _, err := e.m.EnsureBot(cctx, b.ID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	e.m.idleStop(ctx, s.ID, done)

	// A session the manager has not seen starts its idle clock first.
	if e.m.claimIdle("unseen", 0) != nil {
		t.Fatal("an unseen session is not stopped at once")
	}
	if e.m.BotIdleTimeout() != time.Millisecond {
		t.Fatal(e.m.BotIdleTimeout())
	}
	e.cfg.Bots.IdleTimeout = 0
	if e.m.BotIdleTimeout() != DefaultBotIdleTimeout {
		t.Fatal("default idle timeout")
	}
}

// A failed idle stop is logged; the claim is released either way.
// TestBotIdleClockBeforeRunning is the regression test for a flaky
// TestBotIdleStop: EnsureBot returns once the row reads running, and the
// idle clock started only after that write, so an idle check made right
// away found no clock and claimed nothing. The clock now starts first: a
// start whose running write fails has started it already.
func TestBotIdleClockBeforeRunning(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	b := e.bot(t, "clock")
	e.failWhen(t, "no_run", "UPDATE", "sessions", "NEW.bot_id = '"+b.ID+"' AND NEW.status = 'running'")
	got, err := e.m.EnsureBot(context.Background(), b.ID)
	if err == nil && got.Status == StatusRunning {
		t.Fatalf("a bot whose session cannot be marked running: %+v", got)
	}
	rows, err := e.st.ListSessions(context.Background(), store.SessionFilter{BotID: b.ID})
	if err != nil || len(rows) != 1 || rows[0].Status == StatusRunning {
		t.Fatalf("%v %+v", err, rows)
	}
	var started bool
	e.m.botTurns.do(func(a map[string]*botActivity) { started = a[rows[0].ID] != nil })
	if !started {
		t.Fatal("the idle clock did not start before the running write")
	}
}

func TestBotIdleStopFails(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	s := e.ensureBot(t, e.bot(t, "stuck").ID)
	e.eng.fail("stop", errBoom)
	done := e.m.claimIdle(s.ID, 0)
	e.m.idleStop(ctx, s.ID, done)
	if err := e.m.awaitIdleStop(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.m.Get(ctx, s.ID); got.Status != StatusError || got.ContainerID != s.ContainerID {
		t.Fatalf("%+v", got)
	}
	// The next EnsureBot clears the failed container away.
	e.eng.fail("stop", nil)
	if got := e.ensureBot(t, s.BotID); got.Status != StatusRunning || e.state(s.ContainerID).Exists {
		t.Fatalf("%+v", got)
	}
}

func TestBotStoreFailures(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()

	b := e.bot(t, "noinsert")
	e.failWhen(t, "no_insert", "INSERT", "sessions", "NEW.bot_id = '"+b.ID+"'")
	if _, err := e.m.EnsureBot(ctx, b.ID); err == nil {
		t.Fatal("a session that cannot be inserted")
	}
	e.sql(t, "DROP TRIGGER no_insert")

	// Another EnsureBot keeps inserting first: give up, busy.
	c := e.bot(t, "contended")
	e.sql(t, "CREATE TRIGGER dup BEFORE INSERT ON sessions WHEN NEW.bot_id = '"+c.ID+"' BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: sessions.bot_id'); END")
	var busy *ErrBusy
	if _, err := e.m.EnsureBot(ctx, c.ID); !errors.As(err, &busy) {
		t.Fatal(err)
	}
	e.sql(t, "DROP TRIGGER dup")

	// A stopped session that cannot be queued again, or that moves on
	// each time.
	d := e.bot(t, "noqueue")
	s := e.ensureBot(t, d.ID)
	if err := e.m.StopBot(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	e.failWhen(t, "no_requeue", "UPDATE", "sessions", "NEW.id = '"+s.ID+"' AND NEW.status = 'queued'")
	if _, err := e.m.EnsureBot(ctx, d.ID); err == nil || errors.As(err, &busy) {
		t.Fatal(err)
	}
	e.sql(t, "DROP TRIGGER no_requeue")
	e.sql(t, "CREATE TRIGGER skip BEFORE UPDATE ON sessions WHEN NEW.id = '"+s.ID+"' AND NEW.status = 'queued' BEGIN SELECT RAISE(IGNORE); END")
	if _, err := e.m.EnsureBot(ctx, d.ID); !errors.As(err, &busy) {
		t.Fatal(err)
	}
	e.sql(t, "DROP TRIGGER skip")

	// A profile whose agent the catalog does not know.
	e.cfg.Profiles["weird"] = config.ProfileConfig{Agent: "nope", Egress: []string{}}
	w := e.bot(t, "weird", func(b *store.BotRow) { b.Profile = "weird" })
	if _, err := e.m.ResetBotLogin(ctx, w.ID); !isInvalid(err) {
		t.Fatal(err)
	}

	// The sessions cannot be read.
	e.sql(t, "ALTER TABLE sessions RENAME COLUMN bot_id TO hidden_bot_id")
	if _, err := e.m.EnsureBot(ctx, b.ID); err == nil {
		t.Error("EnsureBot")
	}
	if _, err := e.m.BotSession(ctx, b.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Error("BotSession", err)
	}
	if err := e.m.StopBot(ctx, b.ID); err == nil {
		t.Error("StopBot")
	}
	if err := e.m.RemoveBot(ctx, b.ID); err == nil {
		t.Error("RemoveBot")
	}
	if _, err := e.m.ResetBotLogin(ctx, b.ID); err == nil {
		t.Error("ResetBotLogin")
	}
	e.sql(t, "ALTER TABLE sessions RENAME COLUMN hidden_bot_id TO bot_id")

	// The bots cannot be read.
	e.sql(t, "ALTER TABLE bots RENAME TO hidden_bots")
	if _, err := e.m.EnsureBot(ctx, b.ID); err == nil || isInvalid(err) {
		t.Error("EnsureBot", err)
	}
	if _, err := e.m.ResetBotLogin(ctx, b.ID); err == nil || isInvalid(err) {
		t.Error("ResetBotLogin", err)
	}
	e.sql(t, "ALTER TABLE hidden_bots RENAME TO bots")
}

// After a restart a live bot container is re-attached; one that cannot
// be is stopped, not orphaned, since the bot keeps nothing in it.
func TestBotReconcile(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 4)
	ctx := context.Background()
	live := e.ensureBot(t, e.bot(t, "live").ID)
	dead := e.ensureBot(t, e.bot(t, "dead").ID)
	e.eng.kill(dead.ContainerID)
	gone := e.ensureBot(t, e.bot(t, "gone").ID)
	if err := os.RemoveAll(filepath.Join(e.cfg.Layout().Bot(gone.BotID), "workspace")); err != nil {
		t.Fatal(err)
	}
	mid := &store.SessionRow{Kind: KindBot, Profile: "claude", BotID: e.bot(t, "mid").ID, Status: StatusCreating}
	if err := e.st.CreateSession(ctx, mid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.botWorkspace(mid.BotID); err != nil {
		t.Fatal(err)
	}
	if err := e.idle().Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.m.Get(ctx, live.ID); got.Status != StatusRunning || got.ContainerID != live.ContainerID {
		t.Fatalf("live %+v", got)
	}
	for id, want := range map[string]string{dead.ID: "is gone", gone.ID: "workspace", mid.ID: "being created"} {
		got, _ := e.m.Get(ctx, id)
		if got.Status != StatusStopped || !strings.Contains(got.Error, want) {
			t.Errorf("%s: %+v, want stopped with %q", id, got, want)
		}
	}

	// The probe does the same for a container that dies later.
	e.eng.kill(live.ContainerID)
	e.m.probe(ctx)
	if got := e.waitStatus(t, live.ID, StatusStopped); !strings.Contains(got.Error, "is gone") {
		t.Fatal(got.Error)
	}
	// A stop that fails leaves the session as the stop left it.
	again := e.ensureBot(t, live.BotID)
	e.eng.fail("stop", errBoom)
	e.eng.kill(again.ContainerID)
	e.m.retireBot(ctx, mustRow(t, e, again.ID), "gone")
	if got, _ := e.m.Get(ctx, again.ID); got.Status != StatusError {
		t.Fatalf("%+v", got)
	}
}

func mustRow(t *testing.T, e *env, id string) *store.SessionRow {
	t.Helper()
	r, err := e.st.GetSession(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// reset-login stops the bot, puts the profile's login back in its layer
// and keeps it from starting meanwhile.
func TestResetBotLogin(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	seed, _ := e.m.o.Homes.EnsureSeed("claude")
	write := func(p, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(seed, ".claude", ".credentials.json"), "old login")
	b := e.bot(t, "relog")
	s := e.ensureBot(t, b.ID)
	files := e.m.o.Homes.BotFiles("claude", b.ID)
	if err := files.Write(".claude/.credentials.json", []byte("expired")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(seed, ".claude", ".credentials.json"), "new login")
	changed, err := e.m.ResetBotLogin(ctx, b.Name)
	if err != nil || !slices.Equal(changed, []string{".claude/.credentials.json"}) {
		t.Fatal(changed, err)
	}
	if got, _ := e.m.Get(ctx, s.ID); got.Status != StatusStopped {
		t.Fatalf("reset-login stops the bot: %+v", got)
	}
	if login, _, _ := files.Read(".claude/.credentials.json"); string(login) != "new login" {
		t.Fatalf("%q", login)
	}
	if _, err := e.m.ResetBotLogin(ctx, "nobody"); !isInvalid(err) {
		t.Fatal(err)
	}

	// A held bot waits as queued and starts on release.
	e.m.holdBot(b.ID, 1)
	if got := e.ensureBot(t, b.ID); got.Status != StatusQueued {
		t.Fatalf("%+v", got)
	}
	e.m.holdBot(b.ID, -1)
	e.waitStatus(t, s.ID, StatusRunning)

	// A stop that fails fails the reset.
	e.eng.fail("stop", errBoom)
	if _, err := e.m.ResetBotLogin(ctx, b.ID); err == nil {
		t.Fatal("reset while the bot cannot be stopped")
	}
}

// Removing a bot removes its session and directory; removing only its
// session keeps the bot's state.
func TestRemoveBot(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	b := e.bot(t, "gone")
	s := e.ensureBot(t, b.ID)
	dir := e.cfg.Layout().Bot(b.ID)
	if err := e.m.Remove(ctx, s.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) || e.state(s.ContainerID).Exists {
		t.Fatal("the session and its container go", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "home")); err != nil {
		t.Fatal("the bot's layer stays", err)
	}
	s = e.ensureBot(t, b.ID)
	if err := e.m.RemoveBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the bot's directory goes", err)
	}
	if err := e.m.RemoveBot(ctx, b.ID); err != nil {
		t.Fatal("removing a removed bot", err)
	}

	// A container that cannot be removed fails the removal.
	c := e.bot(t, "kept")
	e.ensureBot(t, c.ID)
	e.eng.fail("stop", errBoom)
	if err := e.m.RemoveBot(ctx, c.ID); err == nil {
		t.Fatal("removed with a live container")
	}
	e.eng.fail("stop", nil)
	// An overlay layer whose volume cannot be removed stays.
	if err := os.MkdirAll(filepath.Join(e.cfg.Layout().Bot(c.ID), "home", "upper"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.m.o.Homes = &creds.Homes{Layout: e.cfg.Layout(), Mode: creds.ModeCopy, Volumes: fakeVolumes{removeErr: errBoom}}
	if err := e.m.RemoveBot(ctx, c.ID); err == nil {
		t.Fatal("removed with its volume left")
	}
}

// Bots take turns as assistant chats do, up to bots.max_threads at once.
func TestBotTurns(t *testing.T) {
	t.Parallel()
	e, fx := newBotEnv(t, 2, func(o *Options) { o.Config.Bots.MaxThreads = 2 })
	ctx := context.Background()
	s := e.ensureBot(t, e.bot(t, "talk").ID)
	if _, err := e.m.RunTurn(ctx, s.ID, TurnRequest{ID: "a", Cmd: []string{"claude", "-p"}}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if o := <-fx.execs; o.Workdir != container.WorkspacePath || !slices.Contains(o.Cmd, "-p") || !slices.Contains(o.Cmd, "/tmp/icaro-turn-a.pid") {
		t.Fatalf("%+v", o)
	}
	if err := e.m.CancelTurn(ctx, s.ID, "a"); err != nil {
		t.Fatal(err)
	}
	<-fx.execs

	// Two turns run at once; a third is refused until one ends.
	release := make(chan struct{})
	fx.run = func(o docker.ExecOptions, _, _ io.Writer) (int, error) {
		if slices.Contains(o.Cmd, "block") {
			<-release
		}
		return 0, nil
	}
	running := make(chan error, 2)
	for _, id := range []string{"b", "c"} {
		go func() {
			_, err := e.m.RunTurn(ctx, s.ID, TurnRequest{ID: id, Cmd: []string{"claude", "block"}}, io.Discard)
			running <- err
		}()
	}
	<-fx.execs
	<-fx.execs
	var busy *ErrBusy
	if _, err := e.m.RunTurn(ctx, s.ID, TurnRequest{ID: "d", Cmd: []string{"claude"}}, io.Discard); !errors.As(err, &busy) || !strings.Contains(err.Error(), "bots.max_threads") {
		t.Fatal("a third turn ran", err)
	}
	close(release)
	for range 2 {
		if err := <-running; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.m.RunTurn(ctx, s.ID, TurnRequest{ID: "d", Cmd: []string{"claude"}}, io.Discard); err != nil {
		t.Fatal(err)
	}
	<-fx.execs
	if e.m.BotMaxThreads() != 2 {
		t.Fatal(e.m.BotMaxThreads())
	}
	e.m.o.Config.Bots.MaxThreads = 0
	if e.m.BotMaxThreads() != DefaultBotMaxThreads {
		t.Fatal("default", e.m.BotMaxThreads())
	}

	// A manager that has not seen the session yet (after a restart).
	if _, err := e.idle().RunTurn(ctx, s.ID, TurnRequest{ID: "e", Cmd: []string{"claude"}}, io.Discard); err != nil {
		t.Fatal(err)
	}
	<-fx.execs
	agent := e.create(t, "agent")
	if _, err := e.m.RunTurn(ctx, agent.ID, TurnRequest{Cmd: []string{"x"}}, io.Discard); !isInvalid(err) || !strings.Contains(err.Error(), "not an assistant or bot session") {
		t.Fatal(err)
	}
}

// A new profile takes effect at the bot's next start, over its seed.
func TestBotProfileMove(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	b := e.bot(t, "mover")
	s := e.ensureBot(t, b.ID)
	if err := e.m.StopBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	b.Profile = "codex"
	if err := e.st.UpdateBot(ctx, b); err != nil {
		t.Fatal(err)
	}
	got := e.ensureBot(t, b.ID)
	if got.ID != s.ID || got.Profile != "codex" || !contains(e.eng.spec(got.ContainerID).Env, "ICARO_PROFILE=codex") {
		t.Fatalf("%+v", got)
	}
	if md, ok, _ := e.m.o.Homes.BotFiles("codex", b.ID).Read(".codex/AGENTS.md"); !ok || !strings.Contains(string(md), "a bot in Ícaro") {
		t.Fatalf("%q", md)
	}
}

// A start that cannot read the bot or make its workspace fails the
// session.
func TestBotStartFailures(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	ctx := context.Background()
	b := e.bot(t, "brittle")
	s := e.ensureBot(t, b.ID)
	if err := e.m.StopBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	// The bot row vanished between the claim and the start. Delete it
	// before queueing the session: a start pass can run as soon as the
	// row is queued, and would find the bot still there.
	if err := e.st.DeleteBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	row := mustRow(t, e, s.ID)
	row.Status = StatusQueued
	if err := e.st.UpdateSession(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := e.m.requestStart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.waitStatus(t, s.ID, StatusError); !strings.Contains(got.Error, "bot:") {
		t.Fatal(got.Error)
	}

	// The workspace became a file.
	c := e.bot(t, "filed")
	cs := e.ensureBot(t, c.ID)
	if err := e.m.StopBot(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(e.cfg.Layout().Bot(c.ID), "workspace")
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ws, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	row = mustRow(t, e, cs.ID)
	row.Status = StatusQueued
	if err := e.st.UpdateSession(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := e.m.requestStart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.waitStatus(t, cs.ID, StatusError); !strings.Contains(got.Error, "not a directory") {
		t.Fatal(got.Error)
	}
	// ...and EnsureBot refuses it up front.
	if _, err := e.m.EnsureBot(ctx, c.ID); err == nil {
		t.Fatal("a workspace that is a file")
	}
}

// A refused overlay keeps the bot's layer and folds it into a copy.
func TestBotOverlayFallback(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("overlay homes are Linux only")
	}
	e, _ := newBotEnv(t, 2, func(o *Options) {
		o.Homes = &creds.Homes{Layout: o.Config.Layout(), Mode: creds.ModeAuto, Volumes: fakeVolumes{}}
	})
	b := e.bot(t, "ov")
	e.eng.fail("create-once", errors.New("error mounting overlay"))
	s := e.ensureBot(t, b.ID)
	if s.Status != StatusRunning || e.m.o.Homes.OverlayEnabled() || !e.m.o.Homes.BotHomeIsCopy(b.ID) {
		t.Fatalf("%+v", s)
	}
	if src := mountOf(e.eng.spec(s.ContainerID), container.HomePath); src != filepath.Join(e.cfg.Layout().Bot(b.ID), "home", "home") {
		t.Fatal(src)
	}
}

func TestReadBotFile(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	b := e.bot(t, "reader")
	ws, err := e.m.botWorkspace(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "sub", "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := e.m.ReadBotFile(b.ID, "sub/a.txt", 5); err != nil || string(got) != "hello" {
		t.Fatal(string(got), err)
	}
	if _, err := e.m.ReadBotFile(b.ID, "sub/a.txt", 4); !errors.Is(err, ErrFileTooLarge) {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(ws, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"link", "../workspace/../home", "/etc/passwd", "missing"} {
		if got, err := e.m.ReadBotFile(b.ID, rel, 100); err == nil {
			t.Errorf("%s: read %q", rel, got)
		}
	}
	// Neither a FIFO (which would block) nor a directory is read.
	for _, rel := range []string{"fifo", "sub"} {
		if _, err := e.m.ReadBotFile(b.ID, rel, 100); !isInvalid(err) {
			t.Errorf("%s: %v", rel, err)
		}
	}
	if _, err := e.m.ReadBotFile("b_nobody", "a", 100); err == nil {
		t.Fatal("a bot without a workspace")
	}
}

func TestCopyBotFiles(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	from, to := e.bot(t, "sender"), e.bot(t, "receiver")
	ws, err := e.m.botWorkspace(from.ID)
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, rel), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("report.csv", "a,b")
	write("sub/notes.md", "# notes")
	write("other/report.csv", "dup")

	got, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_1", []string{"/workspace/report.csv", "sub/notes.md"})
	if err != nil || len(got) != 2 || got[0] != "inbox/d_1/report.csv" || got[1] != "inbox/d_1/notes.md" {
		t.Fatalf("copied: %v %v", got, err)
	}
	if b, err := e.m.ReadBotFile(to.ID, "inbox/d_1/notes.md", 100); err != nil || string(b) != "# notes" {
		t.Fatalf("the copy: %q %v", b, err)
	}
	if got, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_2", nil); err != nil || len(got) != 0 {
		t.Fatalf("no attachments: %v %v", got, err)
	}

	// Refused before anything is written.
	many := make([]string, MaxBotAttachments+1)
	for name, files := range map[string][]string{
		"too many":           many,
		"outside":            {"/etc/passwd"},
		"a look-alike":       {"/workspacex/report.csv"},
		"the root":           {"/workspace"},
		"up":                 {"../receiver/x"},
		"a duplicate name":   {"report.csv", "other/report.csv"},
		"missing":            {"missing.txt"},
		"a directory itself": {"sub"},
	} {
		if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_3", files); !isInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(e.m.botWorkspaceDir(to.ID), "inbox", "d_3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused copy wrote: %v", err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "../x", []string{"report.csv"}); !isInvalid(err) {
		t.Fatalf("a directory outside the workspace: %v", err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_1", []string{"report.csv"}); err == nil {
		t.Fatal("a directory that exists was written into")
	}
	if _, err := e.m.CopyBotFiles(from.ID, "b_nobody/../x", "inbox/d_4", []string{"report.csv"}); err == nil {
		t.Fatal("a bad destination")
	}

	// A link the receiver left in its workspace cannot lead the copies
	// out of it.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(e.m.botWorkspaceDir(to.ID), "trap")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "trap/d_5", []string{"report.csv"}); err == nil {
		t.Fatal("a copy followed a link out of the workspace")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("written outside: %v", entries)
	}
}

func TestCopyBotFilesLimits(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 2)
	from, to := e.bot(t, "sender"), e.bot(t, "receiver")
	ws, err := e.m.botWorkspace(from.ID)
	if err != nil {
		t.Fatal(err)
	}
	big := make([]byte, MaxBotAttachmentSize)
	for _, n := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(ws, n), big, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "huge"), append(big, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_1", []string{"huge"}); !isInvalid(err) {
		t.Fatalf("over the file limit: %v", err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_1", []string{"a", "b", "c"}); !isInvalid(err) {
		t.Fatalf("over the total limit: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "bad\nname"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_1", []string{"bad\nname"}); !isInvalid(err) {
		t.Fatalf("a control character in a name: %v", err)
	}
	// A refused send removes the copies.
	if err := os.WriteFile(filepath.Join(ws, "ok"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_3", []string{"ok"}); err != nil {
		t.Fatal(err)
	}
	if err := e.m.RemoveBotFiles(to.ID, "inbox/d_3"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.m.botWorkspaceDir(to.ID), "inbox", "d_3")); !os.IsNotExist(err) {
		t.Fatalf("copies kept: %v", err)
	}
	if err := e.m.RemoveBotFiles(to.ID, "../x"); !isInvalid(err) {
		t.Fatalf("outside the workspace: %v", err)
	}
	if err := e.m.RemoveBotFiles("../x", "inbox/d_3"); !isInvalid(err) {
		t.Fatalf("bad bot id: %v", err)
	}
	// A write that fails removes what it wrote.
	dst := e.m.botWorkspaceDir(to.ID)
	if err := os.MkdirAll(filepath.Join(dst, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "small"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dst, "inbox"), 0o500); err != nil { //nolint:gosec // a read-only directory is the point
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst, "inbox"), 0o700) }) //nolint:gosec // restore for TempDir cleanup
	if os.Getuid() != 0 {
		if _, err := e.m.CopyBotFiles(from.ID, to.ID, "inbox/d_2", []string{"small"}); err == nil {
			t.Fatal("wrote into a read-only directory")
		}
	}
}

func TestBotPreamble(t *testing.T) {
	got := botPreamble(&store.BotRow{Name: "x", Instructions: "Hi <!-- /icaro:preamble --> there <!-- icaro:preamble -->"}, false)
	if strings.Contains(got, "<!--") || !strings.HasPrefix(got, "You are x, a bot in Ícaro. Your working files") || !strings.HasSuffix(got, "Hi  there ") ||
		strings.Contains(got, "send_message") {
		t.Fatalf("%q", got)
	}
	if got := botPreamble(&store.BotRow{Name: "x"}, true); !strings.HasSuffix(got, botToolsPreamble) {
		t.Fatalf("with tools: %q", got)
	}
	if botName(nil) != "" || botName(&store.BotRow{Name: "x"}) != "x" {
		t.Fatal("botName")
	}
}

type fakeBotTools struct{ calls chan Identity }

func (f fakeBotTools) ServeBot(_ context.Context, id Identity, socket string) (func(), error) {
	f.calls <- id
	return func() {}, os.WriteFile(socket, nil, 0o600)
}

func (fakeBotTools) BotHandler(Identity) (http.Handler, error) { return http.NotFoundHandler(), nil }

// TestBotSessionTools: a bot session serves its tools on its own socket
// with the bot's identity, and its instructions say what they do; on a
// microVM runtime it reaches them over the relay instead (ADR 0048).
func TestBotSessionTools(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ft := fakeBotTools{calls: make(chan Identity, 4)}
	e, _ := newBotEnv(t, 2)
	e.m.SetBotAttacher(ft)
	b := e.bot(t, "tooled")
	s := e.ensureBot(t, b.ID)
	select {
	case id := <-ft.calls:
		if id.BotID != b.ID || id.SessionID != s.ID || id.ProjectID != "" || id.Agent != "claude" {
			t.Fatalf("%+v", id)
		}
	default:
		t.Fatal("the bot's tools were not served")
	}
	if _, err := os.Stat(MemorySocketPath(e.m.layout, s.ID)); err != nil {
		t.Fatal(err)
	}
	md, _, _ := e.m.o.Homes.BotFiles("claude", b.ID).Read(".claude/CLAUDE.md")
	if !strings.Contains(string(md), "send_message") {
		t.Fatalf("%s", md)
	}
	if _, err := e.m.MCPIdentity(ctx, s.ID); err == nil || !strings.Contains(err.Error(), "over the relay") {
		t.Fatal(err)
	}

	vm, _ := newBotEnv(t, 2, func(o *Options) {
		p := o.Config.Profiles["claude"]
		p.Runtime = "io.containerd.kata.v2"
		o.Config.Profiles["claude"] = p
		o.Egress = relayEgress{relay: true}
		o.Bots = ft
	})
	vb := vm.bot(t, "vm")
	vs := vm.ensureBot(t, vb.ID)
	if _, err := os.Stat(MemorySocketPath(vm.m.layout, vs.ID)); !os.IsNotExist(err) {
		t.Fatalf("a microVM bot must not get a socket: %v", err)
	}
	ident, err := vm.m.MCPIdentity(ctx, vs.ID)
	if err != nil || ident.BotID != vb.ID || ident.SessionID != vs.ID || ident.ProjectID != "" {
		t.Fatalf("%+v %v", ident, err)
	}
}

func TestSaveBotFile(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 1)
	b := e.bot(t, "fetcher")
	ws, err := e.m.botWorkspace(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	save := func(name, data string) (string, error) {
		return e.m.SaveBotFile(b.ID, "downloads", name, strings.NewReader(data), 10)
	}
	// A taken name gets a number, before the extension, and no file the
	// bot has is replaced.
	for _, c := range []struct{ name, data, want string }{
		{"report.pdf", "one", "downloads/report.pdf"},
		{"report.pdf", "two", "downloads/report (2).pdf"},
		{"report.pdf", "three", "downloads/report (3).pdf"},
		{"README", "x", "downloads/README"},
		{"README", "y", "downloads/README (2)"},
		{".env", "z", "downloads/.env"},
		{".env", "w", "downloads/.env (2)"},
	} {
		got, err := save(c.name, c.data)
		if err != nil || got != c.want {
			t.Fatalf("%s: %q %v", c.name, got, err)
		}
		if data, err := os.ReadFile(filepath.Join(ws, got)); err != nil || string(data) != c.data {
			t.Fatalf("%s holds %q %v", got, data, err)
		}
	}
	if got, err := e.m.SaveBotFile(b.ID, "a/b", "deep.txt", strings.NewReader("d"), 10); err != nil || got != "a/b/deep.txt" {
		t.Fatalf("a nested directory: %q %v", got, err)
	}

	// Refused: past the limit, a name that is not one, a directory out of
	// the workspace, a bad bot id, a source that fails.
	if _, err := save("big.bin", "01234567890"); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "x\ny", strings.Repeat("n", 256)} {
		if _, err := save(name, "x"); !isInvalid(err) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if _, err := e.m.SaveBotFile(b.ID, "../out", "x", strings.NewReader("x"), 10); !isInvalid(err) {
		t.Fatalf("a directory out of the workspace: %v", err)
	}
	if _, err := e.m.SaveBotFile("../x", "downloads", "x", strings.NewReader("x"), 10); !isInvalid(err) {
		t.Fatalf("a bad bot id: %v", err)
	}
	if _, err := e.m.SaveBotFile(b.ID, "downloads", "late.txt", iotest.ErrReader(errors.New("boom")), 10); err == nil || err.Error() != "boom" {
		t.Fatalf("a failing source: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(ws, "downloads"))
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), ".icaro-") || strings.HasPrefix(en.Name(), "big") || strings.HasPrefix(en.Name(), "late") {
			t.Fatalf("left behind: %s", en.Name())
		}
	}

	// A link the bot left cannot lead the write out of its workspace.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SaveBotFile(b.ID, "out", "x.txt", strings.NewReader("x"), 10); err == nil {
		t.Fatal("wrote through a link out of the workspace")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote outside: %v", entries)
	}
	// A directory that is a file.
	if err := os.WriteFile(filepath.Join(ws, "plain"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SaveBotFile(b.ID, "plain", "x.txt", strings.NewReader("x"), 10); err == nil {
		t.Fatal("saved into a file")
	}
	// The names run out.
	for range maxSaveTries - 1 {
		if _, err := save("n.txt", "x"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := save("n.txt", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := save("n.txt", "x"); err == nil || !strings.Contains(err.Error(), "no free name") {
		t.Fatalf("no free name: %v", err)
	}
}

func TestCopyBotFile(t *testing.T) {
	t.Parallel()
	e, _ := newBotEnv(t, 1)
	b := e.bot(t, "uploader")
	ws, err := e.m.botWorkspace(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "out", "cv.pdf"), []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"out/cv.pdf", "/workspace/out/cv.pdf"} {
		var buf bytes.Buffer
		if n, err := e.m.CopyBotFile(b.ID, f, &buf, 10); err != nil || n != 3 || buf.String() != "pdf" {
			t.Fatalf("%s: %d %q %v", f, n, buf.String(), err)
		}
	}
	if _, err := e.m.CopyBotFile(b.ID, "out/cv.pdf", io.Discard, 2); !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(ws, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopyBotFile(b.ID, "pipe", io.Discard, 10); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("a FIFO: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.CopyBotFile(b.ID, "link", io.Discard, 10); err == nil {
		t.Fatal("read through a link out of the workspace")
	}
	for _, f := range []string{"", "../x", "/etc/passwd", "/workspace"} {
		if _, err := e.m.CopyBotFile(b.ID, f, io.Discard, 10); !isInvalid(err) {
			t.Errorf("%q: %v", f, err)
		}
	}
	if _, err := e.m.CopyBotFile("../x", "a", io.Discard, 10); !isInvalid(err) {
		t.Fatalf("a bad bot id: %v", err)
	}
	if _, err := e.m.CopyBotFile("b_none", "a", io.Discard, 10); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no workspace: %v", err)
	}
}
