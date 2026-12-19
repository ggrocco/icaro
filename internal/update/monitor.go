package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"
)

// Channels a daemon may follow (update.channel).
const (
	ChannelStable     = "stable"
	ChannelPrerelease = "prerelease"
)

// ErrChecksOff is returned by Check when update.check is false: the
// daemon makes no request to the release source.
var ErrChecksOff = errors.New("update checks are off (update.check: false)")

// State is what the daemon knows about releases (ADR 0060). It is
// persisted as JSON in the update_state row.
type State struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	Available bool   `json:"available"`
	NotesURL  string `json:"notes_url,omitempty"`
	// CheckedAt is the last attempt; LastSuccess the last one that got
	// an answer. LastError is the last attempt's error, if it failed.
	CheckedAt   time.Time `json:"checked_at,omitzero"`
	LastSuccess time.Time `json:"last_success,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
	// Skipped is the version a person chose to skip; Failed the version
	// whose automatic install was rolled back. Neither is offered again;
	// a later release is.
	Skipped string `json:"skipped,omitempty"`
	Failed  string `json:"failed,omitempty"`
	// Pending is the version staged next to the binary and waiting to be
	// swapped in; PendingSince when it was staged, and Waiting what it
	// waits for (a quiet moment, update.window, a person).
	Pending      string    `json:"pending,omitempty"`
	PendingSince time.Time `json:"pending_since,omitzero"`
	Waiting      string    `json:"waiting,omitempty"`
	// Manual is set when the release.json of Latest says it must be
	// installed by hand: it is only notified.
	Manual bool `json:"manual,omitempty"`
	// LastInstall is the outcome of the last install the daemon tried.
	LastInstall InstallRecord `json:"last_install,omitzero"`
}

// Install outcomes.
const (
	OutcomeInstalled  = "installed"
	OutcomeRolledBack = "rolled_back"
	OutcomeFailed     = "failed" // nothing was swapped in
)

// InstallRecord is one install's outcome.
type InstallRecord struct {
	Version string    `json:"version"`
	From    string    `json:"from,omitempty"`
	Outcome string    `json:"outcome"`
	Error   string    `json:"error,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// offered reports whether the state offers its latest release to the
// daemon running s.Current on channel.
func (s State) offered(channel string) bool {
	if s.Latest == "" || s.Latest == s.Skipped || s.Latest == s.Failed || !Newer(s.Latest, s.Current) {
		return false
	}
	// A development build (dev, a git hash) is never offered a release:
	// `icaro update --yes` still installs one on request.
	if _, ok := parseVersion(s.Current); !ok {
		return false
	}
	v, _ := parseVersion(s.Latest)
	return v.pre == "" || channel == ChannelPrerelease
}

// visible is the part of the state clients are told about when it
// changes: everything but the record of the last check attempt.
func (s State) visible() State {
	s.CheckedAt, s.LastSuccess, s.LastError = time.Time{}, time.Time{}, ""
	return s
}

// StateStore persists the state's JSON (the update_state row).
type StateStore interface {
	LoadState(ctx context.Context) (string, error)
	SaveState(ctx context.Context, state string) error
}

// MonitorConfig configures a Monitor.
type MonitorConfig struct {
	Source  Source
	Current string // the running version
	Store   StateStore
	Log     *slog.Logger
	// Check is update.check; with it false the monitor never asks the
	// source, and Check returns ErrChecksOff.
	Check    bool
	Channel  string        // ChannelStable (default) or ChannelPrerelease
	Interval time.Duration // between checks; jittered by up to 10%
	// FirstDelay is how long after start the first check runs.
	FirstDelay time.Duration
	// Now and After are the clock (faked in tests).
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
	// Jitter returns the extra wait added to an interval of d.
	Jitter func(d time.Duration) time.Duration
}

// Monitor checks the release source on a schedule and holds the result.
// One goroutine, Run, owns the state; the methods ask it over channels.
type Monitor struct {
	cfg  MonitorConfig
	reqs chan func(*monitorLoop)
	done chan struct{} // closed when Run returns
}

// ErrStopped is returned by the methods once Run has returned.
var ErrStopped = errors.New("the update monitor has stopped")

// NewMonitor returns a monitor; nothing happens until Run.
func NewMonitor(cfg MonitorConfig) *Monitor {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Channel == "" {
		cfg.Channel = ChannelStable
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	if cfg.Jitter == nil {
		cfg.Jitter = func(d time.Duration) time.Duration {
			if d < 10 {
				return 0
			}
			return rand.N(d / 10) //nolint:gosec // spreads checks out; not a secret
		}
	}
	return &Monitor{cfg: cfg, reqs: make(chan func(*monitorLoop)), done: make(chan struct{})}
}

// Name names the component.
func (m *Monitor) Name() string { return "update-monitor" }

type checkResult struct {
	rel Release
	err error
}

type monitorLoop struct {
	m        *Monitor
	ctx      context.Context
	st       State
	subs     map[int]chan State
	nextSub  int
	checking bool
	waiters  []chan error
	results  chan checkResult
}

// Run loads the persisted state, then checks on the schedule and serves
// the methods until ctx ends. A failed check is logged and retried at
// the next interval; it never stops the daemon.
func (m *Monitor) Run(ctx context.Context) error {
	defer close(m.done)
	l := &monitorLoop{m: m, ctx: ctx, subs: map[int]chan State{}, results: make(chan checkResult)}
	if raw, err := m.cfg.Store.LoadState(ctx); err != nil {
		m.cfg.Log.Warn("update: could not load the update state", "err", err)
	} else if raw != "" {
		if err := json.Unmarshal([]byte(raw), &l.st); err != nil {
			m.cfg.Log.Warn("update: ignoring an unreadable update state", "err", err)
			l.st = State{}
		}
	}
	l.st.Current = m.cfg.Current
	l.st.Available = l.st.offered(m.cfg.Channel)
	var timer <-chan time.Time
	if m.cfg.Check {
		timer = m.cfg.After(m.cfg.FirstDelay)
	}
	for {
		select {
		case <-ctx.Done():
			for _, w := range l.waiters {
				w <- ctx.Err()
			}
			for _, ch := range l.subs {
				close(ch)
			}
			return nil
		case f := <-m.reqs:
			f(l)
		case <-timer:
			timer = m.cfg.After(m.cfg.Interval + m.cfg.Jitter(m.cfg.Interval))
			l.start()
		case res := <-l.results:
			l.finish(res)
		}
	}
}

// start begins a check unless one is running.
func (l *monitorLoop) start() {
	if l.checking {
		return
	}
	l.checking = true
	src, channel, ctx := l.m.cfg.Source, l.m.cfg.Channel, l.ctx
	go func() {
		var res checkResult
		if channel == ChannelPrerelease {
			res.rel, res.err = src.LatestPrerelease(ctx)
		} else {
			res.rel, res.err = src.Latest(ctx)
		}
		select {
		case l.results <- res:
		case <-ctx.Done():
		}
	}()
}

func (l *monitorLoop) finish(res checkResult) {
	l.checking = false
	before := l.st.visible()
	l.st.CheckedAt = l.m.cfg.Now()
	if res.err != nil {
		l.st.LastError = res.err.Error()
		l.m.cfg.Log.Debug("update: check failed", "err", res.err)
	} else {
		l.st.LastError = ""
		l.st.LastSuccess = l.st.CheckedAt
		l.st.Latest, l.st.NotesURL = res.rel.Version, res.rel.NotesURL
	}
	l.st.Available = l.st.offered(l.m.cfg.Channel)
	l.save()
	if l.st.visible() != before {
		l.publish()
	}
	for _, w := range l.waiters {
		w <- res.err
	}
	l.waiters = nil
}

func (l *monitorLoop) save() {
	b, err := json.Marshal(l.st)
	if err == nil {
		err = l.m.cfg.Store.SaveState(l.ctx, string(b))
	}
	if err != nil && l.ctx.Err() == nil {
		l.m.cfg.Log.Warn("update: could not save the update state", "err", err)
	}
}

func (l *monitorLoop) publish() {
	for _, ch := range l.subs {
		// Each subscriber holds only the newest state.
		select {
		case <-ch:
		default:
		}
		ch <- l.st
	}
}

// do runs f on the loop and waits for it, or for ctx.
func (m *Monitor) do(ctx context.Context, f func(*monitorLoop)) error {
	done := make(chan struct{})
	select {
	case m.reqs <- func(l *monitorLoop) { f(l); close(done) }:
	case <-ctx.Done():
		return ctx.Err()
	case <-m.done:
		return ErrStopped
	}
	<-done
	return nil
}

// State returns the current state.
func (m *Monitor) State(ctx context.Context) (State, error) {
	var st State
	err := m.do(ctx, func(l *monitorLoop) { st = l.st })
	return st, err
}

// Check asks the source now and returns the state after the answer. A
// check already running is joined, not repeated. The returned error is
// the check's own, after the state has recorded it.
func (m *Monitor) Check(ctx context.Context) (State, error) {
	if !m.cfg.Check {
		return State{}, ErrChecksOff
	}
	wait := make(chan error, 1)
	if err := m.do(ctx, func(l *monitorLoop) {
		l.waiters = append(l.waiters, wait)
		l.start()
	}); err != nil {
		return State{}, err
	}
	var checkErr error
	select {
	case checkErr = <-wait:
	case <-ctx.Done():
		return State{}, ctx.Err()
	case <-m.done:
		return State{}, ErrStopped
	}
	st, err := m.State(ctx)
	if err != nil {
		return State{}, err
	}
	return st, checkErr
}

// Skip stops offering version; a later release is offered again. An empty
// version clears the skip.
func (m *Monitor) Skip(ctx context.Context, version string) (State, error) {
	if version != "" {
		if _, ok := parseVersion(version); !ok {
			return State{}, fmt.Errorf("%q is not a release version (e.g. v1.2.3)", version)
		}
		version = "v" + strings.TrimPrefix(version, "v")
	}
	return m.mutate(ctx, func(st *State) { st.Skipped = version })
}

// MarkFailed records that version's automatic install was rolled back,
// so it is not offered again.
func (m *Monitor) MarkFailed(ctx context.Context, version string) (State, error) {
	return m.mutate(ctx, func(st *State) { st.Failed = version })
}

// Edit changes the state with f, saves it, and tells subscribers when
// what they see changed. The installer records its progress with it.
func (m *Monitor) Edit(ctx context.Context, f func(*State)) (State, error) {
	return m.mutate(ctx, f)
}

func (m *Monitor) mutate(ctx context.Context, f func(*State)) (State, error) {
	var st State
	err := m.do(ctx, func(l *monitorLoop) {
		before := l.st.visible()
		f(&l.st)
		l.st.Available = l.st.offered(l.m.cfg.Channel)
		l.save()
		if l.st.visible() != before {
			l.publish()
		}
		st = l.st
	})
	return st, err
}

// Subscribe returns a channel that receives the state whenever what
// clients see of it changes, holding only the newest. The subscription
// ends when ctx does; the channel is closed if the monitor stops.
func (m *Monitor) Subscribe(ctx context.Context) (<-chan State, error) {
	ch := make(chan State, 1)
	var id int
	if err := m.do(ctx, func(l *monitorLoop) {
		id = l.nextSub
		l.nextSub++
		l.subs[id] = ch
	}); err != nil {
		return nil, err
	}
	go func() {
		<-ctx.Done()
		select {
		case m.reqs <- func(l *monitorLoop) { delete(l.subs, id) }:
		case <-m.done:
		}
	}()
	return ch, nil
}
