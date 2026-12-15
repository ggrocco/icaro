package computer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync/atomic"
	"time"

	"icaro/internal/store"
)

// Viewers keeps the people watching desktops and the control lease of
// each screen (ADR 0056). One goroutine owns every viewer connection and
// which one holds a screen's lease. A computer's lease lives in the store
// (computer_takeovers), taken by compare-and-set; a session desktop that
// is not a computer yet keeps its lease here only. A lease is bound to the
// viewer connection that took it: the relay's filter asks the viewer, for
// each key and pointer event, whether it holds the lease now.
//
// A lease ends when the person returns or cancels it, when its viewer
// disconnects (cancelled), after computers.handoff_timeout without input
// (expired), and when the store ends it with its bot's delivery. A lease
// lost without a person deciding files its bot's request again.
type Viewers struct {
	o       ViewerOptions
	reqs    chan func(*hub)
	started chan struct{}
	done    chan struct{}
}

// ViewerStore is what the lease needs of the store.
type ViewerStore interface {
	TakeControl(ctx context.Context, computerID, actor string, now time.Time) (*store.TakeoverRow, error)
	ReturnTakeover(ctx context.Context, computerID, actor string, now time.Time) (*store.TakeoverRow, bool, error)
	CancelTakeover(ctx context.Context, computerID, actor, outcome, reason string, now time.Time) (*store.TakeoverRow, error)
	ReleaseTakeover(ctx context.Context, id, outcome string, now time.Time) (*store.TakeoverRow, *store.TakeoverRow, error)
	OpenTakeover(ctx context.Context, computerID string) (*store.TakeoverRow, error)
	GetTakeover(ctx context.Context, id string) (*store.TakeoverRow, error)
	ListActiveTakeovers(ctx context.Context) ([]*store.TakeoverRow, error)
}

// ViewerOptions configure Viewers.
type ViewerOptions struct {
	Store ViewerStore
	// Invalidate makes the agent's element references on a computer stale
	// once a person drove it (Browsers.Invalidate).
	Invalidate func(ctx context.Context, computerID string) error
	// Poke wakes a bot's inbox: its delivery was handed back.
	Poke func(botID string)
	// Audit records a lease's start and end with the person (ADR 0056).
	Audit func(ctx context.Context, e LeaseEvent)
	// Timeout ends a lease without input for this long
	// (computers.handoff_timeout).
	Timeout time.Duration
	// Tick is how often expiry and the store's view of each lease are
	// checked (default 5s).
	Tick time.Duration
	Now  func() time.Time
	Log  *slog.Logger
}

// LeaseEvent is a lease's start or end, for the audit trail.
type LeaseEvent struct {
	Screen Screen
	// Started is true for a start, false for an end.
	Started bool
	// Actor is the person who took, returned or cancelled the lease, or
	// held it when the daemon ended it.
	Actor string
	// Outcome is how an end ended: returned, cancelled or expired.
	Outcome string
	Reason  string
}

// Screen names a desktop people watch.
type Screen struct {
	// Key identifies the screen: its computer's id, or "session:<id>" for
	// a session desktop that is not a computer.
	Key string
	// Computer is the computer's id; empty when the lease lives in memory.
	Computer string
	// Bot is the bot that owns the computer, whose inbox a hand-back wakes.
	Bot string
	// Session is the session whose desktop it is, for the audit trail.
	Session string
}

// ComputerScreen is the screen of a computer.
func ComputerScreen(c *Computer) Screen {
	s := Screen{Key: c.ID, Computer: c.ID}
	switch c.OwnerKind {
	case store.ComputerOwnerBot:
		s.Bot = c.OwnerID
	case store.ComputerOwnerSession:
		s.Session = c.OwnerID
	}
	return s
}

// SessionScreen is the screen of a session's own desktop, whose lease
// lives in memory.
func SessionScreen(sessionID string) Screen {
	return Screen{Key: "session:" + sessionID, Session: sessionID}
}

// Takeover is a computer's control lease or a bot's request for one, as
// people see it.
type Takeover struct {
	ID          string     `json:"id,omitempty"`
	RequestedBy string     `json:"requested_by,omitempty"`
	Delivery    string     `json:"delivery,omitempty"`
	Tab         string     `json:"tab,omitempty"`
	Message     string     `json:"message,omitempty"`
	Actor       string     `json:"actor,omitempty"`
	Status      string     `json:"status"`
	Outcome     string     `json:"outcome,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
}

func toTakeover(t *store.TakeoverRow) *Takeover {
	return &Takeover{ID: t.ID, RequestedBy: t.RequestedBy, Delivery: t.DeliveryID, Tab: t.Tab, Message: t.Message, Actor: t.Actor,
		Status: t.Status, Outcome: t.Outcome, CreatedAt: t.CreatedAt, StartedAt: t.StartedAt, EndedAt: t.EndedAt}
}

// Takeover statuses and outcomes.
const (
	TakeoverRequested = store.TakeoverRequested
	TakeoverActive    = store.TakeoverActive
	TakeoverEnded     = store.TakeoverEnded
	TakeoverReturned  = store.TakeoverReturned
	TakeoverCancelled = store.TakeoverCancelled
	TakeoverExpired   = store.TakeoverExpired
)

// Errors of the lease.
var (
	// ErrNoViewer is a request naming a viewer connection that is not
	// open on the screen, or not the caller's.
	ErrNoViewer = errors.New("no such viewer")
	// ErrNoLease is a hand-back with no lease or request to end.
	ErrNoLease = errors.New("no takeover")
	// ErrLeaseHeld is a take while someone else holds the lease.
	ErrLeaseHeld = errors.New("someone else has control")
	// ErrBadViewer is a viewer id that cannot name a connection, or one
	// already open.
	ErrBadViewer = errors.New("invalid viewer")
)

// viewerIDRe is what a viewer connection's id may be: the client draws it
// at random for each connection.
var viewerIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// ValidViewerID reports whether id can name a viewer connection.
func ValidViewerID(id string) bool { return viewerIDRe.MatchString(id) }

// DefaultViewerTick is how often leases are checked.
const DefaultViewerTick = 5 * time.Second

// NewViewers returns the viewers' hub; Run must be running.
func NewViewers(o ViewerOptions) *Viewers {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Tick <= 0 {
		o.Tick = DefaultViewerTick
	}
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Minute
	}
	if o.Invalidate == nil {
		o.Invalidate = func(context.Context, string) error { return nil }
	}
	if o.Poke == nil {
		o.Poke = func(string) {}
	}
	if o.Audit == nil {
		o.Audit = func(context.Context, LeaseEvent) {}
	}
	return &Viewers{o: o, reqs: make(chan func(*hub)), started: make(chan struct{}), done: make(chan struct{})}
}

// Name names the component.
func (v *Viewers) Name() string { return "viewers" }

// Viewer is one viewer connection to a screen.
type Viewer struct {
	ID     string
	Actor  string
	Screen Screen
	v      *Viewers
	// control and input are read by the relay's filter for every event;
	// only the hub's loop changes control.
	control atomic.Bool
	input   atomic.Int64
}

// Controls reports whether the connection holds the screen's lease now.
func (w *Viewer) Controls() bool { return w.control.Load() }

// Input records that the connection's input passed the relay, which
// postpones the lease's expiry.
func (w *Viewer) Input() { w.input.Store(w.v.o.Now().UnixNano()) }

// Close ends the viewer connection: a lease it holds is released as
// cancelled.
func (w *Viewer) Close(ctx context.Context) {
	_ = w.v.ask(ctx, func(h *hub) error {
		h.detach(w)
		return nil
	})
}

// screenState is one screen's viewers and lease, owned by the loop.
type screenState struct {
	screen  Screen
	viewers map[string]*Viewer
	holder  *Viewer
	// lease is the computer's active takeover the holder took.
	lease *store.TakeoverRow
	// since is when an in-memory lease started.
	since time.Time
}

// hub is the loop's state.
type hub struct {
	v       *Viewers
	ctx     context.Context
	screens map[string]*screenState
	byID    map[string]*Viewer
}

// Run releases the leases a restart cut, then serves the viewers and
// checks the leases until ctx ends.
func (v *Viewers) Run(ctx context.Context) error {
	defer close(v.done)
	h := &hub{v: v, ctx: context.WithoutCancel(ctx), screens: map[string]*screenState{}, byID: map[string]*Viewer{}}
	h.releaseStale()
	close(v.started)
	t := time.NewTicker(v.o.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case f := <-v.reqs:
			f(h)
		case <-t.C:
			h.check()
		}
	}
}

// ask runs f in the loop and returns its error.
func (v *Viewers) ask(ctx context.Context, f func(*hub) error) error {
	select {
	case <-v.started:
	case <-v.done:
		return fmt.Errorf("%w: viewers are shutting down", ErrUnavailable)
	default:
		return errNotStarted
	}
	reply := make(chan error, 1)
	select {
	case v.reqs <- func(h *hub) { reply <- f(h) }:
	case <-ctx.Done():
		return ctx.Err()
	case <-v.done:
		return fmt.Errorf("%w: viewers are shutting down", ErrUnavailable)
	}
	select {
	case err := <-reply:
		return err
	case <-v.done:
		return fmt.Errorf("%w: viewers are shutting down", ErrUnavailable)
	}
}

// Attach opens viewer connection id of actor on screen s. The id must be
// unused: the client draws a new one for each connection.
func (v *Viewers) Attach(ctx context.Context, s Screen, id, actor string) (*Viewer, error) {
	if !ValidViewerID(id) {
		return nil, fmt.Errorf("%w: a viewer id is 16 to 64 letters, digits, - or _", ErrBadViewer)
	}
	w := &Viewer{ID: id, Actor: actor, Screen: s, v: v}
	err := v.ask(ctx, func(h *hub) error {
		if h.byID[id] != nil {
			return fmt.Errorf("%w: viewer %s is already open", ErrBadViewer, id)
		}
		st := h.screens[s.Key]
		if st == nil {
			st = &screenState{screen: s, viewers: map[string]*Viewer{}}
			h.screens[s.Key] = st
		}
		st.viewers[id] = w
		h.byID[id] = w
		return nil
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// Take gives actor's viewer connection id on screen s the lease: a bot's
// waiting request, or a takeover of the person's own. Someone else's
// lease is ErrLeaseHeld; the person's own, on another connection, moves
// to this one.
func (v *Viewers) Take(ctx context.Context, s Screen, id, actor string) (*Takeover, error) {
	var out *Takeover
	err := v.ask(ctx, func(h *hub) error {
		st := h.screens[s.Key]
		var w *Viewer
		if st != nil {
			w = st.viewers[id]
		}
		if w == nil || w.Actor != actor {
			return fmt.Errorf("%w: viewer %s is not open on this screen", ErrNoViewer, id)
		}
		if st.holder != nil {
			if st.holder.Actor != actor {
				return fmt.Errorf("%w: %s holds it", ErrLeaseHeld, st.holder.Actor)
			}
			// The person's own lease moves to the connection that asks.
			st.holder.control.Store(false)
			h.hold(st, w)
			out = h.view(st)
			return nil
		}
		now := h.v.o.Now()
		if s.Computer != "" {
			t, err := h.v.o.Store.TakeControl(h.ctx, s.Computer, actor, now)
			if errors.Is(err, store.ErrConflict) {
				return fmt.Errorf("%w: someone holds this computer", ErrLeaseHeld)
			}
			if err != nil {
				return err
			}
			st.lease = t
		}
		st.since = now
		h.hold(st, w)
		h.v.o.Audit(h.ctx, LeaseEvent{Screen: s, Started: true, Actor: actor})
		out = h.view(st)
		return nil
	})
	return out, err
}

// Return ends screen s's lease, or the bot's request waiting on it, as
// returned by actor: the bot's turn continues with the resume message
// (ADR 0056).
func (v *Viewers) Return(ctx context.Context, s Screen, actor string) (*Takeover, error) {
	var out *Takeover
	err := v.ask(ctx, func(h *hub) error {
		st := h.screens[s.Key]
		if s.Computer == "" {
			if st == nil || st.holder == nil {
				return fmt.Errorf("%w: nobody has control of this desktop", ErrNoLease)
			}
			out = h.memoryEnd(st, TakeoverReturned)
			h.end(st, actor, TakeoverReturned, "returned by "+actor)
			return nil
		}
		t, resumed, err := h.v.o.Store.ReturnTakeover(h.ctx, s.Computer, actor, h.v.o.Now())
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: nobody has control of this computer, and no bot asked for it", ErrNoLease)
		}
		if err != nil {
			return err
		}
		out = toTakeover(t)
		h.ended(st, t, actor, "returned by "+actor)
		if resumed && s.Bot != "" {
			h.v.o.Poke(s.Bot)
		}
		return nil
	})
	return out, err
}

// Cancel ends screen s's lease, or the bot's request waiting on it, as
// cancelled by actor; the bot's delivery that asked is cancelled with
// it.
func (v *Viewers) Cancel(ctx context.Context, s Screen, actor string) (*Takeover, error) {
	if s.Computer == "" {
		return v.Return(ctx, s, actor) // no bot waits on a session desktop
	}
	var out *Takeover
	err := v.ask(ctx, func(h *hub) error {
		t, err := h.v.o.Store.CancelTakeover(h.ctx, s.Computer, actor, TakeoverCancelled, "cancelled by "+actor, h.v.o.Now())
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: nobody has control of this computer, and no bot asked for it", ErrNoLease)
		}
		if err != nil {
			return err
		}
		out = toTakeover(t)
		h.ended(h.screens[s.Key], t, actor, "cancelled by "+actor)
		return nil
	})
	return out, err
}

// Current returns screen s's open takeover, or ErrNoLease.
func (v *Viewers) Current(ctx context.Context, s Screen) (*Takeover, error) {
	var out *Takeover
	err := v.ask(ctx, func(h *hub) error {
		if s.Computer != "" {
			t, err := h.v.o.Store.OpenTakeover(h.ctx, s.Computer)
			if errors.Is(err, store.ErrNotFound) {
				return ErrNoLease
			}
			if err != nil {
				return err
			}
			out = toTakeover(t)
			return nil
		}
		st := h.screens[s.Key]
		if st == nil || st.holder == nil {
			return ErrNoLease
		}
		out = h.view(st)
		return nil
	})
	return out, err
}

// Holder returns the viewer id holding screen s's lease, or "".
func (v *Viewers) Holder(ctx context.Context, s Screen) (string, error) {
	id := ""
	err := v.ask(ctx, func(h *hub) error {
		if st := h.screens[s.Key]; st != nil && st.holder != nil {
			id = st.holder.ID
		}
		return nil
	})
	return id, err
}

// hold gives w the screen's lease.
func (h *hub) hold(st *screenState, w *Viewer) {
	st.holder = w
	w.input.Store(h.v.o.Now().UnixNano())
	w.control.Store(true)
}

// view is the screen's lease as people see it.
func (h *hub) view(st *screenState) *Takeover {
	if st.lease != nil {
		return toTakeover(st.lease)
	}
	since := st.since
	return &Takeover{Actor: st.holder.Actor, Status: TakeoverActive, CreatedAt: since, StartedAt: &since}
}

// memoryEnd is an in-memory lease as it ends.
func (h *hub) memoryEnd(st *screenState, outcome string) *Takeover {
	t := h.view(st)
	now := h.v.o.Now()
	t.Status, t.Outcome, t.EndedAt = TakeoverEnded, outcome, &now
	return t
}

// ended takes the lease from its holder after the store ended takeover t,
// auditing the end when someone held it.
func (h *hub) ended(st *screenState, t *store.TakeoverRow, actor, reason string) {
	if st == nil || st.holder == nil || st.lease == nil || st.lease.ID != t.ID {
		if t.StartedAt != nil && t.Outcome != "" {
			// Held over a restart, or by no viewer here: still audited.
			h.v.o.Audit(h.ctx, LeaseEvent{Screen: Screen{Key: t.ComputerID, Computer: t.ComputerID}, Actor: actor, Outcome: t.Outcome, Reason: reason})
		}
		if t.StartedAt != nil {
			h.invalidate(t.ComputerID)
		}
		return
	}
	h.end(st, actor, t.Outcome, reason)
}

// end takes the lease from the screen's holder, auditing it, and makes
// the agent look again at a computer a person drove.
func (h *hub) end(st *screenState, actor, outcome, reason string) {
	st.holder.control.Store(false)
	st.holder, st.lease = nil, nil
	h.v.o.Audit(h.ctx, LeaseEvent{Screen: st.screen, Actor: actor, Outcome: outcome, Reason: reason})
	if st.screen.Computer != "" {
		h.invalidate(st.screen.Computer)
	}
	h.drop(st)
}

// invalidate makes a computer's element references stale, bounded so a
// slow driver cannot hold the loop.
func (h *hub) invalidate(computerID string) {
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancel()
	if err := h.v.o.Invalidate(ctx, computerID); err != nil {
		h.v.o.Log.Warn("viewers: invalidate references", "computer", computerID, "err", err)
	}
}

// release ends the holder's lease without a person deciding: the viewer
// disconnected (cancelled) or sent no input for too long (expired). A
// bot's request is filed again.
func (h *hub) release(st *screenState, outcome, reason string) {
	actor := st.holder.Actor
	if st.lease != nil {
		if _, _, err := h.v.o.Store.ReleaseTakeover(h.ctx, st.lease.ID, outcome, h.v.o.Now()); err != nil && !errors.Is(err, store.ErrConflict) {
			h.v.o.Log.Error("viewers: release a lease", "takeover", st.lease.ID, "err", err)
		}
	}
	h.end(st, actor, outcome, reason)
}

// detach closes viewer w, releasing a lease it holds.
func (h *hub) detach(w *Viewer) {
	if h.byID[w.ID] != w {
		return
	}
	delete(h.byID, w.ID)
	st := h.screens[w.Screen.Key]
	if st == nil {
		return
	}
	delete(st.viewers, w.ID)
	if st.holder == w {
		h.release(st, TakeoverCancelled, "the viewer disconnected")
		return
	}
	h.drop(st)
}

// drop forgets a screen nobody watches or holds.
func (h *hub) drop(st *screenState) {
	if len(st.viewers) == 0 && st.holder == nil {
		delete(h.screens, st.screen.Key)
	}
}

// check expires leases without input for Timeout, and lets go of leases
// the store ended (their bot's delivery was cancelled, or the bot went).
func (h *hub) check() {
	now := h.v.o.Now()
	for _, st := range h.screens {
		if st.holder == nil {
			continue
		}
		if last := time.Unix(0, st.holder.input.Load()); now.Sub(last) >= h.v.o.Timeout {
			h.release(st, TakeoverExpired, fmt.Sprintf("no input for %s", h.v.o.Timeout))
			continue
		}
		if st.lease == nil {
			continue
		}
		open, err := h.v.o.Store.OpenTakeover(h.ctx, st.screen.Computer)
		switch {
		case err == nil && open.ID == st.lease.ID && open.Status == TakeoverActive:
		case err == nil || errors.Is(err, store.ErrNotFound):
			outcome := TakeoverCancelled
			if t, gerr := h.v.o.Store.GetTakeover(h.ctx, st.lease.ID); gerr == nil && t.Outcome != "" {
				outcome = t.Outcome
			}
			h.end(st, st.holder.Actor, outcome, "the bot's request ended")
		default:
			h.v.o.Log.Warn("viewers: check a lease", "computer", st.screen.Computer, "err", err)
		}
	}
}

// releaseStale releases every lease a restart left active: the viewer
// connections bound to them are gone (ADR 0056).
func (h *hub) releaseStale() {
	active, err := h.v.o.Store.ListActiveTakeovers(h.ctx)
	if err != nil {
		h.v.o.Log.Error("viewers: list active leases", "err", err)
		return
	}
	for _, t := range active {
		ended, _, err := h.v.o.Store.ReleaseTakeover(h.ctx, t.ID, TakeoverCancelled, h.v.o.Now())
		if err != nil {
			h.v.o.Log.Error("viewers: release a lease after restart", "takeover", t.ID, "err", err)
			continue
		}
		h.v.o.Audit(h.ctx, LeaseEvent{Screen: Screen{Key: t.ComputerID, Computer: t.ComputerID}, Actor: ended.Actor, Outcome: TakeoverCancelled,
			Reason: "the daemon restarted"})
	}
}
