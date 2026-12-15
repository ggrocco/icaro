package update

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeSource answers Latest and LatestPrerelease from its fields.
type fakeSource struct {
	latest, pre Release
	err         error
	calls       chan string
	block       chan struct{} // when set, answers wait for it
}

func (f *fakeSource) answer(ctx context.Context, which string, rel Release) (Release, error) {
	if f.calls != nil {
		f.calls <- which
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return Release{}, ctx.Err()
		}
	}
	return rel, f.err
}

func (f *fakeSource) Latest(ctx context.Context) (Release, error) {
	return f.answer(ctx, "latest", f.latest)
}

func (f *fakeSource) LatestPrerelease(ctx context.Context) (Release, error) {
	return f.answer(ctx, "pre", f.pre)
}

func (f *fakeSource) At(v string) Release { return Release{Version: v} }

// memStore is a StateStore in memory, read and written only by the
// monitor's goroutine and, after it stops, by the test.
type memStore struct {
	raw     string
	loadErr error
	saveErr error
	saves   chan string
}

func (s *memStore) LoadState(context.Context) (string, error) { return s.raw, s.loadErr }

func (s *memStore) SaveState(_ context.Context, raw string) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.raw = raw
	if s.saves != nil {
		s.saves <- raw
	}
	return nil
}

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// startMonitor runs a monitor until the test ends; it returns the monitor
// and the channel its timer waits on, with the durations it asked for.
func startMonitor(t *testing.T, cfg MonitorConfig) (*Monitor, chan time.Time, chan time.Duration, func()) {
	t.Helper()
	fire := make(chan time.Time)
	asked := make(chan time.Duration, 16)
	if cfg.After == nil {
		cfg.After = func(d time.Duration) <-chan time.Time { asked <- d; return fire }
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return t0 }
	}
	if cfg.Jitter == nil {
		cfg.Jitter = func(time.Duration) time.Duration { return time.Minute }
	}
	if cfg.Store == nil {
		cfg.Store = &memStore{}
	}
	m := NewMonitor(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- m.Run(ctx) }()
	stop := func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
	t.Cleanup(func() {
		select {
		case <-m.done:
		default:
			stop()
		}
	})
	return m, fire, asked, stop
}

func TestMonitorChecksOnSchedule(t *testing.T) {
	src := &fakeSource{latest: Release{Version: "v1.2.0", NotesURL: "https://notes"}, calls: make(chan string, 4)}
	saves := make(chan string, 4)
	m, fire, asked, _ := startMonitor(t, MonitorConfig{
		Source: src, Current: "v1.1.0", Check: true, Interval: 24 * time.Hour, FirstDelay: 2 * time.Minute,
		Store: &memStore{saves: saves},
	})
	ctx := context.Background()
	if d := <-asked; d != 2*time.Minute {
		t.Fatalf("first check after %v, want 2m", d)
	}
	sub, err := m.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fire <- t0
	if d := <-asked; d != 24*time.Hour+time.Minute {
		t.Fatalf("next check after %v, want the interval plus jitter", d)
	}
	if c := <-src.calls; c != "latest" {
		t.Fatalf("stable channel asked %q", c)
	}
	st := <-sub
	if !st.Available || st.Latest != "v1.2.0" || st.Current != "v1.1.0" || st.NotesURL != "https://notes" ||
		!st.CheckedAt.Equal(t0) || !st.LastSuccess.Equal(t0) || st.LastError != "" {
		t.Fatalf("state after check: %+v", st)
	}
	var saved State
	if err := json.Unmarshal([]byte(<-saves), &saved); err != nil || saved.Latest != "v1.2.0" {
		t.Fatalf("saved: %+v %v", saved, err)
	}
}

func TestMonitorFailedCheckKeepsLastAnswer(t *testing.T) {
	src := &fakeSource{latest: Release{Version: "v1.2.0"}}
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: src, Current: "v1.1.0", Check: true, Interval: time.Hour})
	ctx := context.Background()
	if _, err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	src.err = errors.New("offline")
	st, err := m.Check(ctx)
	if err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("check error: %v", err)
	}
	if st.LastError != "offline" || st.Latest != "v1.2.0" || !st.Available {
		t.Fatalf("a failed check must keep the last answer: %+v", st)
	}
}

func TestMonitorLoadsStateAndRecomputes(t *testing.T) {
	prev, _ := json.Marshal(State{Current: "v1.0.0", Latest: "v1.2.0", Available: true, Skipped: "v1.2.0", LastSuccess: t0})
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: &fakeSource{}, Current: "v1.1.0", Store: &memStore{raw: string(prev)}})
	st, err := m.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The running version wins, and a skipped release is not offered.
	if st.Current != "v1.1.0" || st.Available || !st.LastSuccess.Equal(t0) {
		t.Fatalf("%+v", st)
	}
}

func TestMonitorSurvivesBadStore(t *testing.T) {
	for _, s := range []*memStore{{loadErr: errors.New("db down")}, {raw: "{not json"}, {saveErr: errors.New("disk full")}} {
		m, _, _, _ := startMonitor(t, MonitorConfig{Source: &fakeSource{latest: Release{Version: "v2.0.0"}}, Current: "v1.0.0", Check: true, Store: s})
		st, err := m.Check(context.Background())
		if err != nil || !st.Available {
			t.Fatalf("%+v %v", st, err)
		}
	}
}

func TestMonitorChecksOff(t *testing.T) {
	src := &fakeSource{calls: make(chan string, 1)}
	m, _, asked, _ := startMonitor(t, MonitorConfig{Source: src, Current: "v1.0.0"})
	if _, err := m.Check(context.Background()); !errors.Is(err, ErrChecksOff) {
		t.Fatalf("check with checks off: %v", err)
	}
	if _, err := m.State(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-asked:
		t.Fatalf("no timer may run with checks off, asked for %v", d)
	case c := <-src.calls:
		t.Fatalf("no request may be made with checks off: %s", c)
	default:
	}
}

func TestMonitorChannels(t *testing.T) {
	src := &fakeSource{latest: Release{Version: "v1.0.0"}, pre: Release{Version: "v1.1.0-rc.1"}, calls: make(chan string, 2)}
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: src, Current: "v1.0.0", Check: true, Channel: ChannelPrerelease})
	st, err := m.Check(context.Background())
	if err != nil || !st.Available || st.Latest != "v1.1.0-rc.1" || <-src.calls != "pre" {
		t.Fatalf("prerelease channel: %+v %v", st, err)
	}
	// On the stable channel a prerelease is never offered, whatever the
	// source says.
	src.latest = Release{Version: "v1.1.0-rc.1"}
	m, _, _, _ = startMonitor(t, MonitorConfig{Source: src, Current: "v1.0.0", Check: true})
	if st, err = m.Check(context.Background()); err != nil || st.Available {
		t.Fatalf("stable channel: %+v %v", st, err)
	}
}

func TestMonitorSkipAndFail(t *testing.T) {
	src := &fakeSource{latest: Release{Version: "v1.2.0"}}
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: src, Current: "v1.1.0", Check: true})
	ctx := context.Background()
	if _, err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	sub, err := m.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Skip(ctx, "not-a-version"); err == nil {
		t.Fatal("a bad version must be refused")
	}
	st, err := m.Skip(ctx, "1.2.0")
	if err != nil || st.Skipped != "v1.2.0" || st.Available {
		t.Fatalf("skip: %+v %v", st, err)
	}
	if got := <-sub; got.Available {
		t.Fatalf("subscribers see the skip: %+v", got)
	}
	// A later release is offered again.
	src.latest = Release{Version: "v1.3.0"}
	if st, _ = m.Check(ctx); !st.Available {
		t.Fatalf("a later release must be offered: %+v", st)
	}
	if st, _ = m.MarkFailed(ctx, "v1.3.0"); st.Available || st.Failed != "v1.3.0" {
		t.Fatalf("failed: %+v", st)
	}
	if st, _ = m.Skip(ctx, ""); st.Skipped != "" {
		t.Fatalf("clear skip: %+v", st)
	}
	// Writing the same skip again publishes nothing new.
	<-sub
	if _, err := m.Skip(ctx, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-sub:
		t.Fatalf("no change, no event: %+v", got)
	default:
	}
}

func TestMonitorJoinsRunningCheck(t *testing.T) {
	src := &fakeSource{latest: Release{Version: "v2.0.0"}, calls: make(chan string, 4), block: make(chan struct{})}
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: src, Current: "v1.0.0", Check: true})
	ctx := context.Background()
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := m.Check(ctx); errs <- err }()
	}
	<-src.calls
	// Wait until the second caller has joined, then let the one request
	// answer both.
	for {
		var n int
		if err := m.do(ctx, func(l *monitorLoop) { n = len(l.waiters) }); err != nil {
			t.Fatal(err)
		}
		if n == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(src.block)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	select {
	case c := <-src.calls:
		t.Fatalf("a second request was made: %s", c)
	default:
	}
}

func TestMonitorStop(t *testing.T) {
	src := &fakeSource{latest: Release{Version: "v2.0.0"}, calls: make(chan string, 1), block: make(chan struct{})}
	m, _, _, stop := startMonitor(t, MonitorConfig{Source: src, Current: "v1.0.0", Check: true})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 1)
	go func() { _, err := m.Check(ctx); errs <- err }()
	<-src.calls
	stop()
	if err := <-errs; !errors.Is(err, context.Canceled) && !errors.Is(err, ErrStopped) {
		t.Fatalf("a check pending at stop: %v", err)
	}
	if _, ok := <-sub; ok {
		t.Fatal("subscriptions close when the monitor stops")
	}
	if _, err := m.State(ctx); !errors.Is(err, ErrStopped) {
		t.Fatalf("after stop: %v", err)
	}
	if _, err := m.Check(ctx); !errors.Is(err, ErrStopped) {
		t.Fatalf("check after stop: %v", err)
	}
}

func TestMonitorCallerContext(t *testing.T) {
	// No Run: a caller waits only as long as its context.
	m := NewMonitor(MonitorConfig{Source: &fakeSource{}, Check: true})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.State(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if _, err := m.Check(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if _, err := m.Subscribe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if m.Name() != "update-monitor" {
		t.Fatal(m.Name())
	}
}

func TestMonitorUnsubscribe(t *testing.T) {
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: &fakeSource{}, Current: "v1.0.0"})
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := m.Subscribe(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	for {
		var n int
		if err := m.do(context.Background(), func(l *monitorLoop) { n = len(l.subs) }); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDefaultJitter(t *testing.T) {
	m := NewMonitor(MonitorConfig{})
	if j := m.cfg.Jitter(5); j != 0 {
		t.Fatalf("tiny interval: %v", j)
	}
	for range 100 {
		if j := m.cfg.Jitter(time.Hour); j < 0 || j >= 6*time.Minute {
			t.Fatalf("jitter %v outside 10%% of an hour", j)
		}
	}
}

func TestMonitorDevBuildIsNotOffered(t *testing.T) {
	m, _, _, _ := startMonitor(t, MonitorConfig{Source: &fakeSource{latest: Release{Version: "v2.0.0"}}, Current: "dev", Check: true})
	st, err := m.Check(context.Background())
	if err != nil || st.Available || st.Latest != "v2.0.0" {
		t.Fatalf("%+v %v", st, err)
	}
}
