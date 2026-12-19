package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Policies of update.auto (mirrors config.UpdateOff/Notify/Install).
const (
	AutoOff     = "off"
	AutoNotify  = "notify"
	AutoInstall = "install"
)

// ErrHandoff is what the installer's Run returns once the new binary is
// swapped in and the watcher runs: the daemon exits cleanly (exit 0, so
// the service manager does not restart it) and the watcher starts the
// new one (ADR 0060).
var ErrHandoff = errors.New("handing off to the new binary")

// ErrNoInstall is wrapped by InstallNow when nothing can be installed:
// the install is not the daemon's to replace, no newer release is
// known, or the release must be installed by hand.
var ErrNoInstall = errors.New("cannot install")

// ErrBusy is returned by the quiet check a handoff runs right before the
// swap when work started since the installer last looked: the handoff is
// undone and the installer waits for the next quiet moment.
var ErrBusy = errors.New("work started during the handoff")

// Waiting reasons shown in State.Waiting.
const (
	WaitQuiet    = "a quiet moment"
	WaitWindow   = "the update window"
	WaitManual   = "a manual install: this release's notes say it cannot be installed automatically; run icaro update --yes"
	WaitDeferred = "a person: no quiet moment came within update.max_defer; install it now from the UI or with icaro update --yes"
	WaitAttached = "a person: this daemon runs in the foreground or under another supervisor, which would not bring it back after an automatic install; install it from the UI or with icaro update --yes"
)

// Stager downloads and stages releases (*Updater).
type Stager interface {
	Manifest(ctx context.Context, rel Release) (Manifest, error)
	Stage(ctx context.Context, rel Release) error
}

// InstallerConfig configures an Installer.
type InstallerConfig struct {
	Monitor *Monitor
	Auto    string  // AutoOff, AutoNotify or AutoInstall
	Install Install // how this binary was installed
	// AutoHandoff reports whether the daemon may hand off on its own:
	// the login service runs it, or it was started detached. Otherwise
	// update.auto: install only records that a person must install.
	AutoHandoff bool
	Stager      Stager
	// Release locates a version's artifacts (Source.At).
	Release func(version string) Release
	// Quiet names the work in flight; none means a quiet moment.
	Quiet func(ctx context.Context) ([]string, error)
	// InWindow reports whether t is inside update.window (nil: always).
	InWindow func(t time.Time) bool
	MaxDefer time.Duration
	// Poll is how often a staged install looks for a quiet moment.
	Poll time.Duration
	// Handoff snapshots the database, runs check (nil when a person
	// forced the install), swaps the staged binary in and starts the
	// watcher (HandoffConfig.Check). After it returns nil the daemon must
	// exit.
	Handoff func(ctx context.Context, from, to string, check func(context.Context) error) error
	// Handoffs and RunDir let Run settle the last handoff at startup
	// (Reconcile); with Handoffs nil it is skipped.
	Handoffs HandoffStore
	RunDir   string
	Now      func() time.Time
	After    func(time.Duration) <-chan time.Time
	Log      *slog.Logger
}

// Installer installs releases in the background (update.auto: install)
// or on request (InstallNow). One goroutine, Run, owns its progress.
type Installer struct {
	cfg  InstallerConfig
	reqs chan installReq
	done chan struct{}
}

type installReq struct {
	reply chan error
}

// NewInstaller returns an installer; nothing happens until Run.
func NewInstaller(cfg InstallerConfig) *Installer {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	if cfg.Poll <= 0 {
		cfg.Poll = 15 * time.Second
	}
	return &Installer{cfg: cfg, reqs: make(chan installReq), done: make(chan struct{})}
}

// Name names the component.
func (in *Installer) Name() string { return "update-installer" }

// Installer phases.
const (
	phaseIdle     = iota
	phaseStaging  // downloading and staging a version
	phaseWaiting  // staged, polling for a quiet moment
	phaseDeferred // staged, waited max_defer: only a person installs it
	phaseHanding  // handing off
)

type stageResult struct {
	version string
	man     Manifest
	err     error
}

type installLoop struct {
	in      *Installer
	ctx     context.Context
	phase   int
	version string // staged or staging
	force   bool   // a person asked: no waiting
	tried   map[string]bool
	staged  chan stageResult
	handed  chan error
	poll    <-chan time.Time
}

// Run serves InstallNow and, with update.auto: install, stages each
// release the monitor offers and swaps it in at the next quiet moment.
// It returns ErrHandoff once the watcher took over.
func (in *Installer) Run(ctx context.Context) error {
	defer close(in.done)
	l := &installLoop{in: in, ctx: ctx, tried: map[string]bool{}, staged: make(chan stageResult, 1), handed: make(chan error, 1)}
	states, err := in.cfg.Monitor.Subscribe(ctx)
	if err != nil {
		return nil // the monitor stopped: the daemon is stopping
	}
	if in.cfg.Handoffs != nil {
		if err := Reconcile(ctx, in.cfg.Monitor, in.cfg.Handoffs, in.cfg.RunDir, in.cfg.Now()); err != nil && ctx.Err() == nil {
			in.cfg.Log.Warn("update: could not settle the last install", "err", err)
		}
	}
	if st, err := in.cfg.Monitor.State(ctx); err == nil {
		l.resume(st)
		l.offer(st)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case st, ok := <-states:
			if !ok {
				return nil
			}
			l.offer(st)
		case r := <-in.reqs:
			r.reply <- l.installNow()
		case res := <-l.staged:
			l.stagedDone(res)
		case <-l.poll:
			l.poll = nil
			l.tryHandoff()
		case err := <-l.handed:
			switch {
			case err == nil:
				return ErrHandoff
			case errors.Is(err, ErrBusy) && !l.force:
				l.phase = phaseWaiting
				l.edit(func(s *State) { s.Waiting = WaitQuiet + " (" + err.Error() + ")" })
				l.poll = l.in.cfg.After(l.in.cfg.Poll)
			default:
				l.fail(l.version, err)
			}
		}
	}
}

// resume drops a pending install that no longer applies after a
// restart: one not newer than this binary, or a binary the daemon may
// not replace. A pending install that still applies is staged again by
// offer (the staged file is verified again each time), keeping its
// PendingSince, so max_defer counts from the first staging.
func (l *installLoop) resume(st State) {
	if st.Pending != "" && (!Newer(st.Pending, st.Current) || !l.in.cfg.Install.SelfInstall()) {
		l.edit(func(s *State) { s.Pending, s.PendingSince, s.Waiting = "", time.Time{}, "" })
	}
}

// offer starts staging the release the monitor offers, when the policy
// is install and the binary is the daemon's to replace.
func (l *installLoop) offer(st State) {
	cfg := l.in.cfg
	if cfg.Auto != AutoInstall || !cfg.Install.SelfInstall() || !st.Available || l.phase != phaseIdle || l.tried[st.Latest] {
		return
	}
	if !cfg.AutoHandoff {
		if st.Waiting != WaitAttached && !st.Manual {
			l.edit(func(s *State) { s.Waiting = WaitAttached })
		}
		return
	}
	l.stage(st.Latest, false)
}

func (l *installLoop) stage(version string, force bool) {
	l.phase, l.version, l.force = phaseStaging, version, force
	l.tried[version] = true
	l.edit(func(s *State) { s.Waiting = "" })
	cfg, ctx := l.in.cfg, l.ctx
	go func() {
		rel := cfg.Release(version)
		man, err := cfg.Stager.Manifest(ctx, rel)
		if err == nil && !man.RequiresManual {
			err = cfg.Stager.Stage(ctx, rel)
		}
		l.staged <- stageResult{version: version, man: man, err: err}
	}()
}

func (l *installLoop) stagedDone(res stageResult) {
	switch {
	case res.err != nil:
		l.fail(res.version, res.err)
	case res.man.RequiresManual:
		l.phase, l.version = phaseIdle, ""
		l.edit(func(s *State) {
			s.Manual = s.Latest == res.version
			s.Pending, s.PendingSince, s.Waiting = "", time.Time{}, WaitManual
		})
		l.in.cfg.Log.Info("update: release requires a manual install", "version", res.version)
	default:
		l.phase = phaseWaiting
		now := l.in.cfg.Now()
		l.edit(func(s *State) {
			if s.Pending != res.version || s.PendingSince.IsZero() {
				s.PendingSince = now
			}
			s.Pending, s.Waiting, s.Manual = res.version, WaitQuiet, false
		})
		l.in.cfg.Log.Info("update: release staged", "version", res.version)
		l.tryHandoff()
	}
}

// tryHandoff hands off when forced, or at a quiet moment inside the
// window; otherwise it records what blocks and polls again, until
// max_defer has passed.
func (l *installLoop) tryHandoff() {
	if l.phase != phaseWaiting {
		return
	}
	cfg := l.in.cfg
	now := cfg.Now()
	if !l.force {
		waiting := ""
		if cfg.InWindow != nil && !cfg.InWindow(now) {
			waiting = WaitWindow
		} else if busy, err := cfg.Quiet(l.ctx); err != nil {
			waiting = WaitQuiet + " (cannot tell what is running: " + err.Error() + ")"
		} else if len(busy) > 0 {
			waiting = WaitQuiet + " (busy: " + strings.Join(busy, ", ") + ")"
		}
		if waiting != "" {
			st, _ := cfg.Monitor.State(l.ctx)
			if cfg.MaxDefer > 0 && !st.PendingSince.IsZero() && now.Sub(st.PendingSince) > cfg.MaxDefer {
				l.phase = phaseDeferred
				l.edit(func(s *State) { s.Waiting = WaitDeferred })
				cfg.Log.Info("update: no quiet moment within max_defer; waiting for a person", "version", l.version)
				return
			}
			l.edit(func(s *State) { s.Waiting = waiting })
			l.poll = cfg.After(cfg.Poll)
			return
		}
	}
	l.phase = phaseHanding
	from, to, ctx := cfg.Monitor.cfg.Current, l.version, l.ctx
	var check func(context.Context) error
	if !l.force {
		check = quietCheck(cfg.Quiet)
	}
	cfg.Log.Info("update: installing", "from", from, "to", to)
	go func() { l.handed <- cfg.Handoff(ctx, from, to, check) }()
}

// quietCheck looks again, right before the swap, for work that started
// since the quiet moment the installer saw.
func quietCheck(quiet func(context.Context) ([]string, error)) func(context.Context) error {
	return func(ctx context.Context) error {
		busy, err := quiet(ctx)
		if err != nil {
			return fmt.Errorf("%w: cannot tell what is running: %w", ErrBusy, err)
		}
		if len(busy) > 0 {
			return fmt.Errorf("%w: %s", ErrBusy, strings.Join(busy, ", "))
		}
		return nil
	}
}

// fail records an install that put nothing in place and goes idle. The
// version is not retried automatically until the daemon restarts.
func (l *installLoop) fail(version string, err error) {
	l.phase, l.version, l.force, l.poll = phaseIdle, "", false, nil
	now, from := l.in.cfg.Now(), l.in.cfg.Monitor.cfg.Current
	l.edit(func(s *State) {
		s.Pending, s.PendingSince, s.Waiting = "", time.Time{}, ""
		s.LastInstall = InstallRecord{Version: version, From: from, Outcome: OutcomeFailed, Error: err.Error(), At: now}
	})
	l.in.cfg.Log.Warn("update: install failed", "version", version, "err", err)
}

func (l *installLoop) installNow() error {
	cfg := l.in.cfg
	if !cfg.Install.SelfInstall() {
		reason := cfg.Install.Reason
		if cfg.Install.Command != "" {
			reason = "it is managed by a package manager: run " + cfg.Install.Command
		}
		return fmt.Errorf("%w: this binary is not the daemon's to replace: %s", ErrNoInstall, reason)
	}
	switch l.phase {
	case phaseStaging:
		l.force = true
		return nil
	case phaseWaiting, phaseDeferred:
		l.force, l.phase, l.poll = true, phaseWaiting, nil
		l.tryHandoff()
		return nil
	case phaseHanding:
		return nil
	}
	st, err := cfg.Monitor.State(l.ctx)
	if err != nil {
		return err
	}
	if st.Latest == "" || !Newer(st.Latest, st.Current) {
		return fmt.Errorf("%w: no newer release is known; check for updates first", ErrNoInstall)
	}
	if st.Manual {
		return fmt.Errorf("%w: %s must be installed by hand: run icaro update --yes", ErrNoInstall, st.Latest)
	}
	l.stage(st.Latest, true)
	return nil
}

func (l *installLoop) edit(f func(*State)) {
	if _, err := l.in.cfg.Monitor.Edit(l.ctx, f); err != nil && l.ctx.Err() == nil {
		l.in.cfg.Log.Warn("update: could not record the install state", "err", err)
	}
}

// InstallNow installs the newest known release without waiting for a
// quiet moment. It returns once the install has started; the daemon
// restarts when it hands off.
func (in *Installer) InstallNow(ctx context.Context) error {
	r := installReq{reply: make(chan error, 1)}
	select {
	case in.reqs <- r:
	case <-ctx.Done():
		return ctx.Err()
	case <-in.done:
		return ErrStopped
	}
	select {
	case err := <-r.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Window returns the update.window predicate for start and end, minutes
// after local midnight. A window that ends before it starts wraps past
// midnight; start == end is the whole day.
func Window(start, end int) func(time.Time) bool {
	return func(t time.Time) bool {
		m := t.Hour()*60 + t.Minute()
		switch {
		case start == end:
			return true
		case start < end:
			return m >= start && m < end
		default:
			return m >= start || m < end
		}
	}
}
