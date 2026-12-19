package update

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeStager answers from its fields; with gate set, Stage waits for it.
type fakeStager struct {
	man      Manifest
	manErr   error
	stageErr error
	gate     chan struct{}
	staged   atomic.Int32
}

func (f *fakeStager) Manifest(_ context.Context, rel Release) (Manifest, error) {
	m := f.man
	m.Version = rel.Version
	return m, f.manErr
}

func (f *fakeStager) Stage(ctx context.Context, _ Release) error {
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.staged.Add(1)
	return f.stageErr
}

// installRig runs a monitor and an installer with fake edges.
type installRig struct {
	m        *Monitor
	in       *Installer
	stager   *fakeStager
	busy     atomic.Value // []string
	quietErr atomic.Value // error wrapper
	inWindow atomic.Bool
	now      atomic.Int64 // unix seconds
	poll     chan time.Time
	handed   chan [2]string
	handErr  atomic.Value
	// during, when set, is the work that starts while the handoff
	// snapshots the database, before its quiet check.
	during  atomic.Value // []string
	checked atomic.Int32 // handoffs that ran a quiet check
	done    chan error
	cancel  context.CancelFunc
	ran     bool  // done has been read
	runErr  error // what Run returned
}

// result waits for Run to return and gives its error.
func (r *installRig) result() error {
	if !r.ran {
		r.runErr, r.ran = <-r.done, true
	}
	return r.runErr
}

type errBox struct{ err error }

func newInstallRig(t *testing.T, auto string, install Install, edit func(*InstallerConfig)) *installRig {
	t.Helper()
	r := &installRig{stager: &fakeStager{}, poll: make(chan time.Time), handed: make(chan [2]string, 4), done: make(chan error, 1)}
	r.busy.Store([]string(nil))
	r.quietErr.Store(errBox{})
	r.handErr.Store(errBox{})
	r.inWindow.Store(true)
	r.now.Store(t0.Unix())
	r.m, _, _, _ = startMonitor(t, MonitorConfig{Current: "v1.0.0"})
	cfg := InstallerConfig{
		Monitor:     r.m,
		Auto:        auto,
		Install:     install,
		Stager:      r.stager,
		AutoHandoff: true,
		Release:     func(v string) Release { return Release{Version: v} },
		Quiet: func(context.Context) ([]string, error) {
			return r.busy.Load().([]string), r.quietErr.Load().(errBox).err
		},
		InWindow: func(time.Time) bool { return r.inWindow.Load() },
		MaxDefer: time.Hour,
		Poll:     time.Second,
		Handoff: func(ctx context.Context, from, to string, check func(context.Context) error) error {
			r.handed <- [2]string{from, to}
			if busy, _ := r.during.Load().([]string); busy != nil {
				r.busy.Store(busy)
			}
			if check != nil {
				r.checked.Add(1)
				if err := check(ctx); err != nil {
					return err
				}
			}
			return r.handErr.Load().(errBox).err
		},
		Now:   func() time.Time { return time.Unix(r.now.Load(), 0).UTC() },
		After: func(time.Duration) <-chan time.Time { return r.poll },
	}
	if edit != nil {
		edit(&cfg)
	}
	r.in = NewInstaller(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- r.in.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = r.result()
	})
	return r
}

// offer makes the monitor offer v1.1.0.
func (r *installRig) offer(t *testing.T) {
	t.Helper()
	if _, err := r.m.Edit(context.Background(), func(s *State) { s.Latest = "v1.1.0" }); err != nil {
		t.Fatal(err)
	}
}

// waitFor polls the monitor's state until cond holds.
func (r *installRig) waitFor(t *testing.T, what string, cond func(State) bool) State {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := r.m.State(context.Background())
		if err == nil && cond(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %+v", what, st)
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *installRig) handoff(t *testing.T) [2]string {
	t.Helper()
	select {
	case h := <-r.handed:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("no handoff")
		return [2]string{}
	}
}

var self = Install{Mode: ModeSelf}

func TestInstallerInstallsAtAQuietMoment(t *testing.T) {
	r := newInstallRig(t, AutoInstall, self, nil)
	r.busy.Store([]string{"1 assistant turn"})
	r.offer(t)
	st := r.waitFor(t, "staged and waiting", func(s State) bool { return strings.Contains(s.Waiting, "busy: 1 assistant turn") })
	if st.Pending != "v1.1.0" || !st.PendingSince.Equal(t0) {
		t.Fatalf("pending: %+v", st)
	}
	r.inWindow.Store(false)
	r.busy.Store([]string(nil))
	r.poll <- t0
	r.waitFor(t, "the window", func(s State) bool { return s.Waiting == WaitWindow })
	r.quietErr.Store(errBox{errors.New("db down")})
	r.inWindow.Store(true)
	r.poll <- t0
	r.waitFor(t, "an unknown load", func(s State) bool { return strings.Contains(s.Waiting, "cannot tell what is running: db down") })
	r.quietErr.Store(errBox{})
	r.poll <- t0
	if h := r.handoff(t); h != [2]string{"v1.0.0", "v1.1.0"} {
		t.Fatalf("handoff %v", h)
	}
	if err := r.result(); !errors.Is(err, ErrHandoff) {
		t.Fatalf("Run: %v", err)
	}
}

// Work that starts while the handoff snapshots the database undoes it:
// the installer waits for the next quiet moment instead of failing the
// install, and hands off then.
func TestInstallerRechecksQuietBeforeSwap(t *testing.T) {
	r := newInstallRig(t, AutoInstall, self, nil)
	r.during.Store([]string{"1 run"})
	r.offer(t)
	r.handoff(t)
	st := r.waitFor(t, "waiting again", func(s State) bool { return strings.Contains(s.Waiting, "work started during the handoff: 1 run") })
	if st.Pending != "v1.1.0" || st.LastInstall.Outcome != "" {
		t.Fatalf("%+v", st)
	}
	r.during.Store([]string(nil))
	r.quietErr.Store(errBox{errors.New("db down")})
	r.busy.Store([]string(nil))
	r.poll <- t0
	r.waitFor(t, "an unknown load", func(s State) bool { return strings.Contains(s.Waiting, "cannot tell what is running: db down") })
	r.quietErr.Store(errBox{})
	r.poll <- t0
	r.handoff(t)
	if err := r.result(); !errors.Is(err, ErrHandoff) {
		t.Fatalf("Run: %v", err)
	}
	if n := r.checked.Load(); n != 2 {
		t.Fatalf("%d quiet checks ran in handoffs", n)
	}
}

// A daemon nothing would bring back after a handoff (a terminal, a
// container, another supervisor) does not install on its own: it records
// that a person must, and a person still can.
func TestInstallerWaitsForAPersonWhenAttached(t *testing.T) {
	r := newInstallRig(t, AutoInstall, self, func(c *InstallerConfig) { c.AutoHandoff = false })
	r.offer(t)
	st := r.waitFor(t, "waiting for a person", func(s State) bool { return s.Waiting == WaitAttached })
	if st.Pending != "" || r.stager.staged.Load() != 0 {
		t.Fatalf("staged on its own: %+v", st)
	}
	if err := r.in.InstallNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.handoff(t)
	if err := r.result(); !errors.Is(err, ErrHandoff) {
		t.Fatalf("Run: %v", err)
	}
}

func TestInstallerDefersAfterMaxDefer(t *testing.T) {
	r := newInstallRig(t, AutoInstall, self, nil)
	r.busy.Store([]string{"1 bot turn"})
	r.offer(t)
	r.waitFor(t, "waiting", func(s State) bool { return strings.Contains(s.Waiting, "busy") })
	r.now.Store(t0.Add(2 * time.Hour).Unix())
	r.poll <- t0
	st := r.waitFor(t, "deferred", func(s State) bool { return s.Waiting == WaitDeferred })
	if st.Pending != "v1.1.0" {
		t.Fatalf("still staged: %+v", st)
	}
	// A person forces it, busy or not.
	if err := r.in.InstallNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.handoff(t)
	if err := r.result(); !errors.Is(err, ErrHandoff) {
		t.Fatalf("Run: %v", err)
	}
	if n := r.checked.Load(); n != 0 {
		t.Fatalf("a forced install ran %d quiet checks", n)
	}
}

func TestInstallerFailures(t *testing.T) {
	t.Run("stage", func(t *testing.T) {
		r := newInstallRig(t, AutoInstall, self, nil)
		r.stager.stageErr = errors.New("checksum mismatch")
		r.offer(t)
		st := r.waitFor(t, "failed", func(s State) bool { return s.LastInstall.Outcome == OutcomeFailed })
		if st.LastInstall.Version != "v1.1.0" || st.LastInstall.From != "v1.0.0" || st.LastInstall.Error != "checksum mismatch" || st.Pending != "" {
			t.Fatalf("%+v", st)
		}
		// The same release is not retried automatically.
		r.offer(t)
		if _, err := r.m.Edit(context.Background(), func(s *State) { s.Skipped = "x" }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
		if n := r.stager.staged.Load(); n != 1 {
			t.Fatalf("staged %d times", n)
		}
	})
	t.Run("manifest", func(t *testing.T) {
		r := newInstallRig(t, AutoInstall, self, nil)
		r.stager.manErr = errors.New("bad signature")
		r.offer(t)
		r.waitFor(t, "failed", func(s State) bool { return s.LastInstall.Error == "bad signature" })
		if r.stager.staged.Load() != 0 {
			t.Fatal("nothing is staged after a bad manifest")
		}
	})
	t.Run("handoff", func(t *testing.T) {
		r := newInstallRig(t, AutoInstall, self, nil)
		r.handErr.Store(errBox{errors.New("snapshot: disk full")})
		r.offer(t)
		r.handoff(t)
		st := r.waitFor(t, "failed", func(s State) bool { return s.LastInstall.Outcome == OutcomeFailed })
		if st.LastInstall.Error != "snapshot: disk full" || st.Pending != "" {
			t.Fatalf("%+v", st)
		}
	})
}

func TestInstallerManualRelease(t *testing.T) {
	r := newInstallRig(t, AutoInstall, self, nil)
	r.stager.man.RequiresManual = true
	r.offer(t)
	st := r.waitFor(t, "manual", func(s State) bool { return s.Manual })
	if st.Waiting != WaitManual || st.Pending != "" || r.stager.staged.Load() != 0 {
		t.Fatalf("%+v", st)
	}
	if err := r.in.InstallNow(context.Background()); !errors.Is(err, ErrNoInstall) || !strings.Contains(err.Error(), "by hand") {
		t.Fatal(err)
	}
}

func TestInstallerNotifyInstallsOnRequest(t *testing.T) {
	r := newInstallRig(t, AutoNotify, self, nil)
	ctx := context.Background()
	if err := r.in.InstallNow(ctx); !errors.Is(err, ErrNoInstall) || !strings.Contains(err.Error(), "no newer release") {
		t.Fatalf("nothing known: %v", err)
	}
	r.stager.gate = make(chan struct{})
	r.busy.Store([]string{"1 agent step"})
	r.offer(t)
	time.Sleep(10 * time.Millisecond)
	if r.stager.staged.Load() != 0 {
		t.Fatal("notify stages nothing by itself")
	}
	if err := r.in.InstallNow(ctx); err != nil {
		t.Fatal(err)
	}
	// Asked again while it stages, and while it hands off: one install.
	if err := r.in.InstallNow(ctx); err != nil {
		t.Fatal(err)
	}
	close(r.stager.gate)
	r.handoff(t)
	if err := r.in.InstallNow(ctx); err != nil && !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	if err := r.result(); !errors.Is(err, ErrHandoff) {
		t.Fatalf("Run: %v", err)
	}
	if err := r.in.InstallNow(ctx); !errors.Is(err, ErrStopped) {
		t.Fatalf("after Run: %v", err)
	}
}

func TestInstallerRefusesOtherInstalls(t *testing.T) {
	ctx := context.Background()
	brew := Install{Mode: ModePackageManager, Command: "brew upgrade --cask icaro"}
	r := newInstallRig(t, AutoInstall, brew, nil)
	r.offer(t)
	if err := r.in.InstallNow(ctx); !errors.Is(err, ErrNoInstall) || !strings.Contains(err.Error(), "brew upgrade") {
		t.Fatal(err)
	}
	if r.stager.staged.Load() != 0 {
		t.Fatal("a package manager's binary is never staged")
	}
	r2 := newInstallRig(t, AutoInstall, Install{Mode: ModeUnsupported, Reason: "the binary is not writable"}, nil)
	if err := r2.in.InstallNow(ctx); !errors.Is(err, ErrNoInstall) || !strings.Contains(err.Error(), "not writable") {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := r2.in.InstallNow(cctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestInstallerResume(t *testing.T) {
	// A pending install older than this binary is dropped at startup.
	m, _, _, _ := startMonitor(t, MonitorConfig{Current: "v1.2.0"})
	if _, err := m.Edit(context.Background(), func(s *State) { s.Pending, s.Waiting = "v1.1.0", WaitQuiet }); err != nil {
		t.Fatal(err)
	}
	h := &memHandoffs{loadErr: errors.New("db down")}
	in := NewInstaller(InstallerConfig{Monitor: m, Auto: AutoInstall, Install: self, Handoffs: h, RunDir: t.TempDir()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- in.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _ := m.State(ctx)
		if st.Pending == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending not dropped: %+v", st)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if in.Name() != "update-installer" {
		t.Fatal(in.Name())
	}
}

func TestInstallerKeepsPendingSince(t *testing.T) {
	r := newInstallRig(t, AutoInstall, self, func(c *InstallerConfig) {})
	first := t0.Add(-30 * time.Minute)
	if _, err := r.m.Edit(context.Background(), func(s *State) { s.Pending, s.PendingSince = "v1.1.0", first }); err != nil {
		t.Fatal(err)
	}
	r.busy.Store([]string{"1 desktop viewer"})
	r.offer(t)
	st := r.waitFor(t, "waiting", func(s State) bool { return strings.Contains(s.Waiting, "busy") })
	if !st.PendingSince.Equal(first) {
		t.Fatalf("a restaged release keeps its first staging time: %v", st.PendingSince)
	}
}

func TestInstallerStopsWithTheMonitor(t *testing.T) {
	m, _, _, stop := startMonitor(t, MonitorConfig{Current: "v1.0.0"})
	stop()
	if err := NewInstaller(InstallerConfig{Monitor: m}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The monitor stopping under a running installer ends it too.
	m2, _, _, stop2 := startMonitor(t, MonitorConfig{Current: "v1.0.0"})
	in := NewInstaller(InstallerConfig{Monitor: m2})
	done := make(chan error, 1)
	go func() { done <- in.Run(context.Background()) }()
	time.Sleep(10 * time.Millisecond)
	stop2()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWindow(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.UTC) }
	day := Window(9*60, 17*60)
	night := Window(22*60, 6*60)
	all := Window(0, 0)
	for _, tc := range []struct {
		w    func(time.Time) bool
		t    time.Time
		want bool
	}{
		{day, at(9, 0), true}, {day, at(16, 59), true}, {day, at(17, 0), false}, {day, at(8, 59), false},
		{night, at(23, 0), true}, {night, at(5, 59), true}, {night, at(6, 0), false}, {night, at(12, 0), false},
		{all, at(3, 0), true},
	} {
		if got := tc.w(tc.t); got != tc.want {
			t.Fatalf("%v: %v", tc.t, got)
		}
	}
}
