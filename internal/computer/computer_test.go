package computer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/paths"
	"icaro/internal/store"
)

// fakeRuntime stands in for Docker. A start can be held at gate.
type fakeRuntime struct {
	mu       sync.Mutex
	started  []container.ComputerSpec
	stopped  []container.ComputerAttachment
	alive    map[string]bool
	swept    map[string]bool
	pins     []string
	startErr error
	pinErr   error
	gate     chan struct{} // when set, Start waits for a value
	entered  chan string   // Start sends the computer id here when set
	bridged  string
	desktop  string
}

func newFakeRuntime() *fakeRuntime { return &fakeRuntime{alive: map[string]bool{}} }

func (f *fakeRuntime) Pin(_ context.Context, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pins = append(f.pins, ref)
	if f.pinErr != nil {
		return "", f.pinErr
	}
	if strings.Contains(ref, "@") {
		return ref, nil
	}
	return ref + "@sha256:" + itoa(len(f.pins)), nil
}

func itoa(n int) string { return strconv.Itoa(n) }

func (f *fakeRuntime) Start(_ context.Context, s container.ComputerSpec) (container.ComputerAttachment, error) {
	if f.entered != nil {
		f.entered <- s.ID
	}
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return container.ComputerAttachment{}, f.startErr
	}
	f.started = append(f.started, s)
	att := container.ComputerAttachment{Container: "ctr-" + s.ID + "-" + itoa(len(f.started)), Proxy: "proxy-" + s.ID, Network: "net-" + s.ID}
	f.alive[att.Container] = true
	return att, nil
}

func (f *fakeRuntime) Stop(_ context.Context, att container.ComputerAttachment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, att)
	delete(f.alive, att.Container)
}

func (f *fakeRuntime) Alive(_ context.Context, c string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c == "broken" {
		return false, errors.New("inspect failed")
	}
	return f.alive[c], nil
}

func (f *fakeRuntime) Sweep(_ context.Context, keep map[string]bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swept = keep
	return nil
}

func (f *fakeRuntime) Bridge(_ context.Context, c, user string, in io.Reader, out io.Writer) error {
	f.mu.Lock()
	f.bridged = c + " as " + user
	f.mu.Unlock()
	_, err := io.Copy(out, in)
	return err
}

// Desktop is a stand-in x11vnc: it records the relay and echoes what the
// viewer sends.
func (f *fakeRuntime) Desktop(_ context.Context, c, user string, in io.Reader, out io.Writer) error {
	f.mu.Lock()
	f.desktop = c + " as " + user
	f.mu.Unlock()
	_, err := io.Copy(out, in)
	return err
}

func (f *fakeRuntime) counts() (started, stopped int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.started), len(f.stopped)
}

// env is a manager over a real store and a fake runtime, with a clock
// the test moves.
type env struct {
	t   *testing.T
	st  *store.Store
	fs  *failStore
	rt  *fakeRuntime
	m   *Manager
	clk clock
	cfg *config.Config
	lay paths.Layout
}

func newEnv(t *testing.T, maxActive int) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Limits: config.Limits{MemoryMB: 1024, CPUs: 1, Pids: 256},
		Computers: config.ComputersConfig{MaxActive: maxActive, IdleTimeout: time.Minute, Image: "computer:latest",
			Profiles: map[string]config.ComputerProfile{
				"web":    {Egress: []string{"*"}, Runtime: "runc", Resolution: "1280x800", ShmMB: 512, Limits: config.ComputerLimits{MemoryMB: 3072}},
				"vendor": {Egress: []string{"portal.vendor.com"}},
			}},
	}
	e := &env{t: t, st: st, fs: &failStore{Store: st, fail: map[string]error{}}, rt: newFakeRuntime(), cfg: cfg, lay: paths.Layout{Root: t.TempDir()}}
	e.clk.set(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	e.m = New(Options{Store: e.fs, Config: cfg, Layout: e.lay, Runtime: e.rt, UID: 1000, GID: 1000, Tick: time.Hour,
		SlotWait: 200 * time.Millisecond, Now: e.clk.now,
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		PickRuntime: func(_ context.Context, rt string) (string, error) { return rt + "!", nil }})
	return e
}

// failStore is the store with an error injected per method.
type failStore struct {
	*store.Store
	mu   sync.Mutex
	fail map[string]error
}

func (f *failStore) set(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[method] = err
}

func (f *failStore) err(method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fail[method]
}

func (f *failStore) EnsureComputer(ctx context.Context, kind, id, profile string) (*store.ComputerRow, error) {
	if err := f.err("EnsureComputer"); err != nil {
		return nil, err
	}
	return f.Store.EnsureComputer(ctx, kind, id, profile)
}

func (f *failStore) GetComputer(ctx context.Context, id string) (*store.ComputerRow, error) {
	if err := f.err("GetComputer"); err != nil {
		return nil, err
	}
	return f.Store.GetComputer(ctx, id)
}

func (f *failStore) GetComputerByOwner(ctx context.Context, kind, id string) (*store.ComputerRow, error) {
	if err := f.err("GetComputerByOwner"); err != nil {
		return nil, err
	}
	return f.Store.GetComputerByOwner(ctx, kind, id)
}

func (f *failStore) ListComputers(ctx context.Context, statuses ...string) ([]*store.ComputerRow, error) {
	if err := f.err("ListComputers"); err != nil {
		return nil, err
	}
	return f.Store.ListComputers(ctx, statuses...)
}

func (f *failStore) UpdateComputer(ctx context.Context, c *store.ComputerRow, from ...string) error {
	if err := f.err("UpdateComputer"); err != nil {
		return err
	}
	return f.Store.UpdateComputer(ctx, c, from...)
}

func (f *failStore) GetSession(ctx context.Context, id string) (*store.SessionRow, error) {
	if err := f.err("GetSession"); err != nil {
		return nil, err
	}
	return f.Store.GetSession(ctx, id)
}

func (f *failStore) DeleteComputer(ctx context.Context, id string) error {
	if err := f.err("DeleteComputer"); err != nil {
		return err
	}
	return f.Store.DeleteComputer(ctx, id)
}

// clock is a time the test moves and the manager reads.
type clock struct{ ns atomic.Int64 }

func (c *clock) set(t time.Time)         { c.ns.Store(t.UnixNano()) }
func (c *clock) now() time.Time          { return time.Unix(0, c.ns.Load()).UTC() }
func (c *clock) advance(d time.Duration) { c.set(c.now().Add(d)) }

// run starts the manager until the test ends.
func (e *env) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.m.Run(ctx); close(done) }()
	<-e.m.started
	e.t.Cleanup(func() { cancel(); <-done })
}

// bot creates a bot with computer profile comp.
func (e *env) bot(name, comp string) Owner {
	e.t.Helper()
	b := &store.BotRow{Name: name, Profile: "claude", Computer: comp}
	if err := e.st.CreateBot(context.Background(), b); err != nil {
		e.t.Fatal(err)
	}
	return Bot(b.ID)
}

func TestEnsureStartsAndPins(t *testing.T) {
	e := newEnv(t, 2)
	e.run()
	ctx := context.Background()
	owner := e.bot("scout", "web")
	c, err := e.m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != store.ComputerRunning || c.Profile != "web" || c.Image != "computer:latest@sha256:1" || c.Runtime != "runc!" ||
		c.LastUsedAt == nil || !c.LastUsedAt.Equal(e.clk.now()) || c.OwnerID != owner.ID {
		t.Fatalf("computer %+v", c)
	}
	s := e.rt.started[0]
	if s.ID != c.ID || s.Resolution != "1280x800" || s.ShmBytes != 512<<20 || s.Limits.MemoryBytes != 3072<<20 ||
		s.Limits.Pids != 256 || s.Limits.NanoCPUs != 1e9 || s.User != "1000:1000" || strings.Join(s.Egress, ",") != "*" ||
		s.Browser != e.lay.BotBrowser(owner.ID) || s.Downloads != e.lay.BotDownloads(owner.ID) || s.Uploads != e.lay.BotUploads(owner.ID) {
		t.Fatalf("spec %+v", s)
	}
	for _, d := range []string{s.Browser, s.Downloads, s.Uploads} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, fi, err)
		}
	}
	// Running: no second start.
	if _, err := e.m.Ensure(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.rt.counts(); n != 1 {
		t.Fatalf("started %d times", n)
	}
	// A stop keeps the pinned image; the next start uses it.
	if err := e.m.Stop(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.m.Get(ctx, owner); c.Status != store.ComputerStopped || c.Image != "computer:latest@sha256:1" {
		t.Fatalf("stopped %+v", c)
	}
	if _, stops := e.rt.counts(); stops != 1 || e.rt.stopped[0].Container == "" {
		t.Fatalf("stop %+v", e.rt.stopped)
	}
	e.cfg.Computers.Image = "computer:next"
	staged := filepath.Join(s.Uploads, "1-x", "cv.pdf")
	if err := os.MkdirAll(filepath.Dir(staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Ensure(ctx, owner); err != nil {
		t.Fatal(err)
	}
	// Files staged for the last browser go.
	if entries, err := os.ReadDir(s.Uploads); err != nil || len(entries) != 0 {
		t.Fatalf("uploads after a start: %v %v", entries, err)
	}
	if e.rt.started[1].Image != "computer:latest@sha256:1" || e.rt.pins[1] != "computer:latest@sha256:1" {
		t.Fatalf("the pinned image is kept: %+v %v", e.rt.started[1], e.rt.pins)
	}
	// Stopping a stopped computer, or one that never ran, is a no-op.
	if err := e.m.StopBot(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Stop(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Stop(ctx, e.bot("never", "web")); err != nil {
		t.Fatal(err)
	}

	// Reset wipes the profile and forgets the image.
	marker := filepath.Join(e.lay.BotBrowser(owner.ID), "Cookies")
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.ResetBot(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile kept: %v", err)
	}
	if c, _ := e.m.Get(ctx, owner); c.Image != "" || c.Status != store.ComputerStopped {
		t.Fatalf("after reset %+v", c)
	}
	if c, err := e.m.Ensure(ctx, owner); err != nil || c.Image != "computer:next@sha256:3" {
		t.Fatalf("a reset computer pins the current image: %+v %v", c, err)
	}
	// Reset of a computer that never ran wipes what is left.
	never := e.bot("fresh", "web")
	if err := os.MkdirAll(e.lay.BotBrowser(never.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Reset(ctx, never); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.lay.BotBrowser(never.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("left-over profile not wiped")
	}

	// The bridge runs into the running container as the computer's user.
	var out strings.Builder
	if err := e.m.Bridge(ctx, owner, strings.NewReader("hi"), &out); err != nil || out.String() != "hi" ||
		!strings.HasSuffix(e.rt.bridged, " as 1000:1000") {
		t.Fatalf("bridge %q %q %v", out.String(), e.rt.bridged, err)
	}
	if err := e.m.Bridge(ctx, never, strings.NewReader(""), io.Discard); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no computer: %v", err)
	}
	// So does the screen's relay.
	out.Reset()
	if err := e.m.Desktop(ctx, owner, strings.NewReader("RFB"), &out); err != nil || out.String() != "RFB" ||
		!strings.HasSuffix(e.rt.desktop, " as 1000:1000") {
		t.Fatalf("desktop %q %q %v", out.String(), e.rt.desktop, err)
	}
	if err := e.m.Stop(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Bridge(ctx, owner, strings.NewReader(""), io.Discard); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stopped: %v", err)
	}
	if err := e.m.Desktop(ctx, owner, strings.NewReader(""), io.Discard); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stopped: %v", err)
	}
}

func TestProfileRules(t *testing.T) {
	e := newEnv(t, 2)
	e.run()
	ctx := context.Background()
	if _, err := e.m.Ensure(ctx, Bot("b_missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing bot: %v", err)
	}
	none := e.bot("plain", "")
	if _, err := e.m.Ensure(ctx, none); !errors.Is(err, ErrNoComputer) || !strings.Contains(err.Error(), "--computer") {
		t.Fatalf("no computer: %v", err)
	}
	gone := e.bot("gone", "unlisted")
	if _, err := e.m.Ensure(ctx, gone); !errors.Is(err, ErrNoComputer) || !strings.Contains(err.Error(), "not in computers.profiles") {
		t.Fatalf("unlisted profile: %v", err)
	}
	if _, err := e.m.Ensure(ctx, Owner{Kind: "robot", ID: "r1"}); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("other owner: %v", err)
	}
	if _, _, err := e.m.Dirs(Bot("../x")); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("a bad id names no directory: %v", err)
	}
	if _, err := e.m.UploadDir(Bot("../x")); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("a bad id names no upload directory: %v", err)
	}
	paused := e.bot("paused", "web")
	if err := e.st.SetBotStatus(ctx, paused.ID, store.BotPaused, store.BotActive); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Ensure(ctx, paused); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("paused bot: %v", err)
	}
	// Get shows a computer that never ran as stopped under its profile,
	// paused or not.
	if c, err := e.m.Get(ctx, paused); err != nil || c.Status != store.ComputerStopped || c.Profile != "web" || c.ID != "" {
		t.Fatalf("get never-run %+v %v", c, err)
	}
	if _, err := e.m.Get(ctx, none); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("get without a computer: %v", err)
	}
	if err := e.m.Reset(ctx, Bot("../x")); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("reset a bad id: %v", err)
	}

	// A new computer profile is a new boundary: the running computer is
	// stopped and started again under it.
	owner := e.bot("mover", "web")
	c1, err := e.m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := e.st.GetBot(ctx, owner.ID)
	b.Computer = "vendor"
	if err := e.st.UpdateBot(ctx, b); err != nil {
		t.Fatal(err)
	}
	c2, err := e.m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if c2.ID != c1.ID || c2.Profile != "vendor" || c2.Runtime != "!" {
		t.Fatalf("moved %+v", c2)
	}
	if starts, stops := e.rt.counts(); starts != 2 || stops != 1 {
		t.Fatalf("starts %d stops %d", starts, stops)
	}
}

func TestStartFailures(t *testing.T) {
	e := newEnv(t, 2)
	e.run()
	ctx := context.Background()
	owner := e.bot("flaky", "web")
	e.rt.startErr = errors.New("no such image")
	if _, err := e.m.Ensure(ctx, owner); err == nil || !strings.Contains(err.Error(), "did not start: no such image") {
		t.Fatalf("start error: %v", err)
	}
	c, _ := e.m.Get(ctx, owner)
	if c.Status != store.ComputerStopped || c.Error != "no such image" {
		t.Fatalf("failed start recorded %+v", c)
	}
	e.rt.startErr, e.rt.pinErr = nil, errors.New("pull denied")
	if _, err := e.m.Ensure(ctx, owner); err == nil || !strings.Contains(err.Error(), "pull denied") {
		t.Fatalf("pin error: %v", err)
	}
	e.rt.pinErr = nil
	e.m.o.PickRuntime = func(context.Context, string) (string, error) { return "", container.ErrNoComputerRuntime }
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, container.ErrNoComputerRuntime) {
		t.Fatalf("runtime error: %v", err)
	}
	e.m.o.PickRuntime = func(_ context.Context, rt string) (string, error) { return rt, nil }
	// A profile removed from the config after the row was written.
	row, _ := e.st.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	delete(e.cfg.Computers.Profiles, "vendor")
	b, _ := e.st.GetBot(ctx, owner.ID)
	b.Computer = "vendor"
	_ = e.st.UpdateBot(ctx, b)
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("unlisted: %v", err)
	}
	row.Profile = "vendor"
	if err := e.m.start(ctx, row); err == nil {
		t.Fatal("start under an unlisted profile")
	}
	// A directory that is a file cannot be the profile.
	b.Computer = "web"
	_ = e.st.UpdateBot(ctx, b)
	if err := os.RemoveAll(e.lay.BotBrowser(owner.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.lay.BotBrowser(owner.ID), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Ensure(ctx, owner); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file as directory: %v", err)
	}
	if err := os.Remove(e.lay.BotBrowser(owner.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.lay.Bot(owner.ID)+"x", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.ensureDir(filepath.Join(e.lay.Bot(owner.ID)+"x", "d")); err == nil {
		t.Fatal("mkdir under a file")
	}
	if c, err := e.m.Ensure(ctx, owner); err != nil || c.Error != "" {
		t.Fatalf("a good start clears the error: %+v %v", c, err)
	}
}

// TestCapAndQueue checks computers.max_active: a start over the cap
// waits for a slot and gets one when a computer stops; one that waits
// longer than SlotWait fails with ErrNoSlot.
func TestCapAndQueue(t *testing.T) {
	e := newEnv(t, 1)
	e.m.o.SlotWait = time.Minute
	e.run()
	ctx := context.Background()
	a, b := e.bot("alpha", "web"), e.bot("beta", "web")
	if _, err := e.m.Ensure(ctx, a); err != nil {
		t.Fatal(err)
	}
	// A caller that gives up leaves its place in the queue to the next.
	gaveUp, cancel := context.WithCancel(ctx)
	c := e.bot("gamma", "web")
	left := make(chan error, 1)
	go func() { _, err := e.m.Ensure(gaveUp, c); left <- err }()
	time.Sleep(50 * time.Millisecond)
	got := make(chan error, 1)
	go func() { _, err := e.m.Ensure(ctx, b); got <- err }()
	// beta waits while alpha runs.
	select {
	case err := <-got:
		t.Fatalf("beta started over the cap: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("gave up: %v", err)
	}
	if err := e.m.Stop(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := <-got; err != nil {
		t.Fatalf("beta after the slot freed: %v", err)
	}
	if cb, _ := e.m.Get(ctx, b); cb.Status != store.ComputerRunning {
		t.Fatalf("beta %+v", cb)
	}
	if cc, _ := e.m.Get(ctx, c); cc.Status != store.ComputerStopped {
		t.Fatalf("gamma gave up but started: %+v", cc)
	}

	// A slot that never frees: ErrNoSlot after SlotWait.
	e2 := newEnv(t, 1)
	e2.run()
	if _, err := e2.m.Ensure(ctx, e2.bot("one", "web")); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := e2.m.Ensure(ctx, e2.bot("two", "web")); !errors.Is(err, ErrNoSlot) || !strings.Contains(err.Error(), "computers.max_active") {
		t.Fatalf("no slot: %v", err)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Fatalf("gave up after %v, before SlotWait", d)
	}
}

// TestRequestsDuringAStart checks that a start in flight answers every
// ensure that waited on it, and that a stop asked meanwhile runs after it.
func TestRequestsDuringAStart(t *testing.T) {
	e := newEnv(t, 2)
	e.rt.gate, e.rt.entered = make(chan struct{}), make(chan string, 4)
	e.run()
	ctx := context.Background()
	owner := e.bot("slow", "web")
	errs := make(chan error, 3)
	go func() { _, err := e.m.Ensure(ctx, owner); errs <- err }()
	<-e.rt.entered
	go func() { _, err := e.m.Ensure(ctx, owner); errs <- err }()
	time.Sleep(50 * time.Millisecond) // the second ensure is asked before the stop
	go func() { errs <- e.m.Stop(ctx, owner) }()
	time.Sleep(50 * time.Millisecond)
	if c, _ := e.m.Get(ctx, owner); c.Status != store.ComputerStarting {
		t.Fatalf("while starting %+v", c)
	}
	close(e.rt.gate)
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if starts, stops := e.rt.counts(); starts != 1 || stops != 1 {
		t.Fatalf("starts %d stops %d", starts, stops)
	}
	if c, _ := e.m.Get(ctx, owner); c.Status != store.ComputerStopped {
		t.Fatalf("the stop ran after the start: %+v", c)
	}
}

// TestIdleStop checks computers.idle_timeout, and that a computer a
// person holds is not idle.
func TestIdleStop(t *testing.T) {
	e := newEnv(t, 2)
	e.m.o.Tick = 10 * time.Millisecond
	ctx := context.Background()
	idle, held := e.bot("idle", "web"), e.bot("held", "web")
	e.run()
	if _, err := e.m.Ensure(ctx, idle); err != nil {
		t.Fatal(err)
	}
	ch, err := e.m.Ensure(ctx, held)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.TakeControl(ctx, ch.ID, "ana", e.clk.now()); err != nil {
		t.Fatal(err)
	}
	// Not yet idle.
	e.clk.advance(30 * time.Second)
	time.Sleep(60 * time.Millisecond)
	if _, stops := e.rt.counts(); stops != 0 {
		t.Fatal("stopped before the idle timeout")
	}
	if err := e.m.Touch(ctx, "c_missing"); err == nil {
		t.Fatal("touch of a missing computer")
	}
	e.clk.advance(2 * time.Minute)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, _ := e.m.Get(ctx, idle); c.Status == store.ComputerStopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle computer not stopped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if c, _ := e.m.Get(ctx, held); c.Status != store.ComputerRunning {
		t.Fatalf("held computer stopped: %+v", c)
	}
}

// TestReconcile checks a daemon restart: a cut-short start is undone, a
// running computer whose bot still has it is kept, and the rest stop.
func TestReconcile(t *testing.T) {
	e := newEnv(t, 4)
	ctx := context.Background()
	mk := func(owner Owner, profile, status, ctr string) *store.ComputerRow {
		row, err := e.st.EnsureComputer(ctx, owner.Kind, owner.ID, profile)
		if err != nil {
			t.Fatal(err)
		}
		row.Status, row.ContainerID, row.ProxyID, row.Network = status, ctr, "p-"+ctr, "n-"+ctr
		if err := e.st.UpdateComputer(ctx, row, store.ComputerStopped); err != nil {
			t.Fatal(err)
		}
		return row
	}
	keep := mk(e.bot("keep", "web"), "web", store.ComputerRunning, "live")
	e.rt.alive["live"] = true
	dead := mk(e.bot("dead", "web"), "web", store.ComputerRunning, "dead")
	moved := mk(e.bot("moved", "vendor"), "web", store.ComputerRunning, "moved")
	e.rt.alive["moved"] = true
	broken := mk(e.bot("broken", "web"), "web", store.ComputerRunning, "broken")
	half := mk(e.bot("half", "web"), "web", store.ComputerStarting, "half")
	paused := e.bot("paused", "web")
	pr := mk(paused, "web", store.ComputerRunning, "paused")
	e.rt.alive["paused"] = true
	if err := e.st.SetBotStatus(ctx, paused.ID, store.BotPaused, store.BotActive); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*store.ComputerRow{dead, moved, broken, half, pr} {
		if c, _ := e.st.GetComputer(ctx, r.ID); c.Status != store.ComputerStopped || c.ContainerID != "" {
			t.Fatalf("%s not stopped: %+v", r.ID, c)
		}
	}
	if c, _ := e.st.GetComputer(ctx, keep.ID); c.Status != store.ComputerRunning || c.ContainerID != "live" {
		t.Fatalf("kept %+v", c)
	}
	if len(e.rt.swept) != 1 || !e.rt.swept[keep.ID] {
		t.Fatalf("sweep keeps %v", e.rt.swept)
	}
	if _, stops := e.rt.counts(); stops != 5 {
		t.Fatalf("stops %d", stops)
	}
}

func TestShutdown(t *testing.T) {
	e := newEnv(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.m.Run(ctx); close(done) }()
	cancel()
	<-done
	if _, err := e.m.Ensure(context.Background(), e.bot("late", "web")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("after shutdown: %v", err)
	}
	// A caller that gives up before the loop takes its request: Run has
	// started but is still reconciling.
	e2 := newEnv(t, 1)
	close(e2.m.started)
	gone, stop := context.WithCancel(context.Background())
	stop()
	if err := e2.m.ask(gone, &request{op: opStop, id: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

// TestBeforeRun: Run starts once Docker answers. Until then Ensure fails
// at once, and Stop and Reset settle a stopped computer themselves,
// instead of waiting for a loop that is not there (a bot paused while
// Docker is down would hang). A computer the store says runs is left to
// Reconcile, which a bot's own change may wait for.
func TestBeforeRun(t *testing.T) {
	e := newEnv(t, 1)
	ctx := context.Background()
	owner := e.bot("early", "web")
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Docker") {
		t.Fatalf("ensure before Run: %v", err)
	}
	if err := e.m.Stop(ctx, owner); err != nil {
		t.Fatalf("stop a stopped computer: %v", err)
	}
	browser, _, _ := e.m.Dirs(owner)
	if err := os.MkdirAll(browser, 0o700); err != nil {
		t.Fatal(err)
	}
	row, err := e.st.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Image = "computer@sha256:old"
	if err := e.st.UpdateComputer(ctx, row, store.ComputerStopped); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Reset(ctx, owner); err != nil {
		t.Fatalf("reset a stopped computer: %v", err)
	}
	if _, err := os.Stat(browser); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("browser profile kept: %v", err)
	}
	if row, _ = e.st.GetComputer(ctx, row.ID); row.Image != "" {
		t.Fatalf("pinned image kept: %+v", row)
	}

	row.Status, row.ContainerID = store.ComputerRunning, "c-old"
	if err := e.st.UpdateComputer(ctx, row, store.ComputerStopped); err != nil {
		t.Fatal(err)
	}
	for name, op := range map[string]func(context.Context, Owner) error{"stop": e.m.Stop, "reset": e.m.Reset} {
		if err := op(ctx, owner); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s a running computer before Run: %v", name, err)
		}
	}
	if err := e.m.StopBot(ctx, owner.ID); err != nil {
		t.Fatalf("a bot's change waits for Reconcile: %v", err)
	}
	// Run reconciles first: the container is gone, so the computer stops.
	e.run()
	if err := e.m.Stop(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if row, _ = e.st.GetComputer(ctx, row.ID); row.Status != store.ComputerStopped || row.ContainerID != "" {
		t.Fatalf("after Reconcile: %+v", row)
	}
}

func TestDefaults(t *testing.T) {
	m := New(Options{Config: &config.Config{}})
	if m.MaxActive() != 1 || m.IdleTimeout() != 15*time.Minute || m.o.SlotWait != DefaultSlotWait || m.o.Tick != 30*time.Second ||
		m.User() == "0:0" {
		t.Fatalf("defaults %+v", m.o)
	}
	m = New(Options{Config: &config.Config{}, UID: 0, GID: 5})
	if m.User() != "1000:1000" {
		t.Fatalf("a root daemon's computers run as 1000: %s", m.User())
	}
}

// TestStoreFailures checks that a failing store is reported, never
// swallowed into a wrong state.
func TestStoreFailures(t *testing.T) {
	e := newEnv(t, 2)
	e.run()
	ctx := context.Background()
	boom := errors.New("db down")
	owner := e.bot("fragile", "web")
	for method, call := range map[string]func() error{
		"EnsureComputer":     func() error { _, err := e.m.Ensure(ctx, owner); return err },
		"GetComputerByOwner": func() error { _, err := e.m.Get(ctx, owner); return err },
		"ListComputers":      func() error { return e.m.Reconcile(ctx) },
	} {
		e.fs.set(method, boom)
		if err := call(); !errors.Is(err, boom) {
			t.Fatalf("%s: %v", method, err)
		}
		e.fs.set(method, nil)
	}
	e.fs.set("GetComputerByOwner", boom)
	if err := e.m.Stop(ctx, owner); !errors.Is(err, boom) {
		t.Fatalf("stop: %v", err)
	}
	if err := e.m.Bridge(ctx, owner, strings.NewReader(""), io.Discard); !errors.Is(err, boom) {
		t.Fatalf("bridge: %v", err)
	}
	if err := e.m.Desktop(ctx, owner, strings.NewReader(""), io.Discard); !errors.Is(err, boom) {
		t.Fatalf("desktop: %v", err)
	}
	e.fs.set("GetComputerByOwner", nil)

	// The loop reports what it cannot read or write.
	e.fs.set("GetComputer", boom)
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, boom) {
		t.Fatalf("loop read: %v", err)
	}
	e.fs.set("GetComputer", nil)
	e.fs.set("UpdateComputer", boom)
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, boom) {
		t.Fatalf("claim: %v", err)
	}
	e.fs.set("UpdateComputer", nil)
	// A computer whose row went away answers not found.
	row, _ := e.st.GetComputerByOwner(ctx, owner.Kind, owner.ID)
	if err := e.st.DeleteComputer(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.ask(ctx, &request{op: opStop, id: row.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}

	// An unreadable count is taken as full; the start waits and then
	// gives up.
	e.fs.set("ListComputers", boom)
	if _, err := e.m.Ensure(ctx, owner); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("count: %v", err)
	}
	e.fs.set("ListComputers", nil)
	c, err := e.m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.Stop(ctx, owner); err != nil {
		t.Fatal(err)
	}
	l := &loop{busy: map[string]*request{}, pending: map[string][]*request{}, waiters: map[string][]*request{}}
	e.fs.set("ListComputers", boom)
	e.m.idle(ctx, l) // logged, nothing stopped
	e.fs.set("ListComputers", nil)
	if len(l.busy) != 0 {
		t.Fatal("idle stopped on a failed list")
	}

	// A stop whose state cannot be written is reported.
	row, _ = e.st.GetComputer(ctx, c.ID)
	row.Status = store.ComputerRunning
	e.fs.set("UpdateComputer", boom)
	if err := e.m.stop(ctx, row, false); !errors.Is(err, boom) {
		t.Fatalf("stop write: %v", err)
	}
	// A failed start whose failure cannot be recorded still fails.
	row.Status = store.ComputerStarting
	e.rt.startErr = errors.New("no image")
	if err := e.m.start(ctx, row); err == nil || !strings.Contains(err.Error(), "no image") {
		t.Fatalf("start: %v", err)
	}
	// A started computer whose running state cannot be written is
	// stopped again.
	e.rt.startErr = nil
	_, before := e.rt.counts()
	if err := e.m.start(ctx, row); !errors.Is(err, boom) {
		t.Fatalf("start write: %v", err)
	}
	if _, after := e.rt.counts(); after != before+1 {
		t.Fatal("the containers of an unrecorded start were left running")
	}
	e.fs.set("UpdateComputer", nil)
	// A wipe needs the owner's directories.
	if err := e.m.stop(ctx, &store.ComputerRow{ID: "c_x", OwnerKind: store.ComputerOwnerSession, OwnerID: "../s"}, true); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("wipe without directories: %v", err)
	}
	if _, err := e.m.bringUp(ctx, &store.ComputerRow{ID: "c_x", OwnerKind: store.ComputerOwnerSession, OwnerID: "../s", Profile: "web"}); !errors.Is(err, ErrNoComputer) {
		t.Fatalf("start without directories: %v", err)
	}
}

// TestAskWhileShuttingDown checks a caller that waits for an answer when
// the loop ends, or when the caller gives up.
func TestAskWhileShuttingDown(t *testing.T) {
	e := newEnv(t, 1)
	e.rt.gate, e.rt.entered = make(chan struct{}), make(chan string, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.m.Run(ctx); close(done) }()
	// Before Run starts, ask refuses with errNotStarted, and the start
	// below would never reach the runtime.
	<-e.m.started
	owner := e.bot("hold", "web")
	errs := make(chan error, 1)
	go func() { _, err := e.m.Ensure(context.Background(), owner); errs <- err }()
	<-e.rt.entered
	cancel()
	<-done
	if err := <-errs; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("shutdown while waiting: %v", err)
	}
	close(e.rt.gate)

	e2 := newEnv(t, 1)
	e2.rt.gate, e2.rt.entered = make(chan struct{}), make(chan string, 2)
	e2.run()
	wctx, wcancel := context.WithCancel(context.Background())
	go func() { _, err := e2.m.Ensure(wctx, e2.bot("wait", "web")); errs <- err }()
	<-e2.rt.entered
	wcancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("gave up while starting: %v", err)
	}
	close(e2.rt.gate)
}

// TestRootDaemonChownsDirectories checks that a root daemon gives a new
// directory to the computer's user.
func TestRootDaemonChownsDirectories(t *testing.T) {
	old := daemonUID
	t.Cleanup(func() { daemonUID = old })
	daemonUID = func() int { return 0 }
	e := newEnv(t, 1)
	e.m.o.UID, e.m.o.GID = os.Getuid(), os.Getgid() // a chown to ourselves works unprivileged
	dir := filepath.Join(t.TempDir(), "browser")
	if err := e.m.ensureDir(dir); err != nil {
		t.Fatal(err)
	}
}
