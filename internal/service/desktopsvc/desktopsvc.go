// Package desktopsvc is the service layer of the desktop viewer (ADR 0050,
// ADR 0056, ADR 0045): it finds a session's desktop or a bot's computer,
// audits every open and close in the vault's trail, relays the screen
// through the RFB filter, and serves the control lease.
//
// A viewer connection names itself with an id the client draws (the
// WebSocket's ?viewer=). The connection is view-only until that id takes
// the screen's lease: the filter passes key and pointer events only while
// it holds it. A connection without an id stays view-only.
package desktopsvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"icaro/internal/bots"
	"icaro/internal/computer"
	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/vault"
)

// Sessions is what the viewer needs of session.Manager.
type Sessions interface {
	Get(ctx context.Context, id string) (*session.Session, error)
	Desktop(ctx context.Context, id string) (*session.DesktopTarget, error)
	DesktopStream(ctx context.Context, id string, in io.Reader, out io.Writer) error
}

// Audit records desktop opens and closes (vault.Service).
type Audit interface {
	Record(ctx context.Context, a vault.Actor, action, outcome, reason string) error
}

// Bots finds a bot by name or id (bots.Manager).
type Bots interface {
	Get(ctx context.Context, ref string) (*bots.Bot, error)
}

// Computers is what a bot's desktop, and a coding session's computer,
// need of the computers (computer.Manager).
type Computers interface {
	HasComputer(ctx context.Context, owner computer.Owner) bool
	Get(ctx context.Context, owner computer.Owner) (*computer.Computer, error)
	Ensure(ctx context.Context, owner computer.Owner) (*computer.Computer, error)
	Desktop(ctx context.Context, owner computer.Owner, in io.Reader, out io.Writer) error
}

// Leases keeps the viewer connections and the control lease of each
// screen (computer.Viewers).
type Leases interface {
	Attach(ctx context.Context, s computer.Screen, id, actor string) (*computer.Viewer, error)
	Take(ctx context.Context, s computer.Screen, id, actor string) (*computer.Takeover, error)
	Return(ctx context.Context, s computer.Screen, actor string) (*computer.Takeover, error)
	Cancel(ctx context.Context, s computer.Screen, actor string) (*computer.Takeover, error)
	Current(ctx context.Context, s computer.Screen) (*computer.Takeover, error)
}

// Takeover is a screen's control lease, or a bot's request for one.
type Takeover = computer.Takeover

// LeaseEvent is a lease's start or end.
type LeaseEvent = computer.LeaseEvent

// Service serves desktops.
type Service struct {
	sessions  Sessions
	audit     Audit
	bots      Bots
	computers Computers
	leases    Leases
}

// New returns the service. Until SetLeases, every view is view-only;
// until SetComputers, bots' computers are unavailable.
func New(sessions Sessions, audit Audit) *Service { return &Service{sessions: sessions, audit: audit} }

// SetLeases attaches the viewers' hub.
func (s *Service) SetLeases(l Leases) { s.leases = l }

// SetComputers attaches bots' and coding sessions' computers.
func (s *Service) SetComputers(b Bots, c Computers) { s.bots, s.computers = b, c }

// View is one open desktop view.
type View struct {
	s       *Service
	who     vault.Actor
	what    string
	started time.Time
	stream  func(ctx context.Context, in io.Reader, out io.Writer) error
	// viewer is the connection's place in the hub; nil when it is
	// view-only for good.
	viewer *computer.Viewer
}

// Open finds session id's desktop and records principal opening it, as
// viewer connection viewer ("" for view-only). With no record there is
// no view: an audit failure is returned. A session whose profile names a
// computer profile shows its computer, started if it is not running
// (ADR 0053, settled question 2).
func (s *Service) Open(ctx context.Context, principal, id, viewer string) (*View, error) {
	if err := checkViewer(viewer); err != nil {
		return nil, err
	}
	if s.sessionComputer(ctx, id) {
		return s.openSessionComputer(ctx, principal, id, viewer)
	}
	tgt, err := s.sessions.Desktop(ctx, id)
	if err != nil {
		return nil, mapErr(err)
	}
	v := &View{s: s, who: vault.Actor{Principal: principal, SessionID: tgt.SessionID, Profile: tgt.Profile},
		stream: func(ctx context.Context, in io.Reader, out io.Writer) error {
			return s.sessions.DesktopStream(ctx, tgt.SessionID, in, out)
		}}
	return v, s.open(ctx, v, computer.SessionScreen(tgt.SessionID), viewer)
}

// openSessionComputer starts session id's computer and records principal
// opening its desktop.
func (s *Service) openSessionComputer(ctx context.Context, principal, id, viewer string) (*View, error) {
	ses, err := s.sessions.Get(ctx, id)
	if err != nil {
		return nil, mapErr(err)
	}
	owner := computer.Session(ses.ID)
	c, err := s.computers.Ensure(ctx, owner)
	if err != nil {
		return nil, mapErr(err)
	}
	v := &View{s: s, who: vault.Actor{Principal: principal, SessionID: ses.ID, Profile: ses.Profile}, what: "computer " + c.ID,
		stream: func(ctx context.Context, in io.Reader, out io.Writer) error {
			return s.computers.Desktop(ctx, owner, in, out)
		}}
	return v, s.open(ctx, v, computer.ComputerScreen(c), viewer)
}

// sessionComputer reports whether session id's desktop is its computer:
// its profile names a computer profile.
func (s *Service) sessionComputer(ctx context.Context, id string) bool {
	return s.computers != nil && s.computers.HasComputer(ctx, computer.Session(id))
}

// OpenBot starts bot ref's computer and records principal opening its
// desktop, as viewer connection viewer ("" for view-only).
func (s *Service) OpenBot(ctx context.Context, principal, ref, viewer string) (*View, error) {
	if err := checkViewer(viewer); err != nil {
		return nil, err
	}
	b, owner, err := s.botComputer(ctx, ref)
	if err != nil {
		return nil, err
	}
	c, err := s.computers.Ensure(ctx, owner)
	if err != nil {
		return nil, mapErr(err)
	}
	v := &View{s: s, who: vault.Actor{Principal: principal, Profile: b.Profile}, what: botWhat(b, c),
		stream: func(ctx context.Context, in io.Reader, out io.Writer) error {
			return s.computers.Desktop(ctx, owner, in, out)
		}}
	return v, s.open(ctx, v, computer.ComputerScreen(c), viewer)
}

// open records v's open and attaches its viewer connection.
func (s *Service) open(ctx context.Context, v *View, screen computer.Screen, viewer string) error {
	if err := s.audit.Record(ctx, v.who, vault.ActionDesktop, vault.OutcomeOK, v.what); err != nil {
		return errors.Join(errors.New("audit the desktop open"), err)
	}
	v.started = time.Now()
	if viewer == "" || s.leases == nil {
		return nil
	}
	w, err := s.leases.Attach(ctx, screen, viewer, v.who.Principal)
	if err != nil {
		err = mapErr(err)
		v.Close(ctx, err)
		return err
	}
	v.viewer = w
	return nil
}

// Stream relays the screen: in carries the viewer's input, through the
// RFB filter, and out the screen, until either ends. Input the filter
// refuses ends the view with ErrRefused.
func (v *View) Stream(ctx context.Context, in io.Reader, out io.Writer) error {
	var c Control = viewOnly{}
	if v.viewer != nil {
		c = v.viewer
	}
	pr, pw := io.Pipe()
	filtered := make(chan error, 1)
	go func() {
		err := FilterRFB(pw, in, c)
		_ = pw.CloseWithError(err)
		filtered <- err
	}()
	err := v.stream(ctx, pr, out)
	// The relay is gone: the filter's next write fails. Its read ends
	// when the caller closes in.
	_ = pr.Close()
	select {
	case ferr := <-filtered:
		if errors.Is(ferr, ErrRefused) {
			return ferr
		}
	default:
	}
	return err
}

// Close records the view ending, with err when it ended in one, and
// releases the lease its connection holds.
func (v *View) Close(ctx context.Context, err error) {
	ctx = context.WithoutCancel(ctx)
	if v.viewer != nil {
		v.viewer.Close(ctx)
	}
	reason := "open " + time.Since(v.started).Round(time.Second).String()
	if v.what != "" {
		reason = v.what + ", " + reason
	}
	outcome := vault.OutcomeOK
	if err != nil {
		outcome, reason = vault.OutcomeError, reason+": "+err.Error()
	}
	_ = v.s.audit.Record(ctx, v.who, vault.ActionDesktopClose, outcome, reason)
}

// viewOnly is the control of a connection that never takes the lease.
type viewOnly struct{}

func (viewOnly) Controls() bool { return false }
func (viewOnly) Input()         {}

// TakeSession gives viewer connection viewer of principal the control
// lease of session id's desktop.
func (s *Service) TakeSession(ctx context.Context, principal, id, viewer string) (*Takeover, error) {
	screen, err := s.sessionScreen(ctx, id)
	if err != nil {
		return nil, err
	}
	if viewer == "" {
		return nil, &service.BadRequest{Msg: "viewer is required: the id of the desktop connection that takes control"}
	}
	t, err := s.leases.Take(ctx, screen, viewer, principal)
	return t, mapErr(err)
}

// ReleaseSession hands back the control lease of session id's desktop.
func (s *Service) ReleaseSession(ctx context.Context, principal, id string) (*Takeover, error) {
	screen, err := s.sessionScreen(ctx, id)
	if err != nil {
		return nil, err
	}
	t, err := s.leases.Return(ctx, screen, principal)
	return t, mapErr(err)
}

// BotTakeover returns bot ref's open takeover: a person's control lease
// or the bot's request for one; nil when there is none.
func (s *Service) BotTakeover(ctx context.Context, ref string) (*Takeover, error) {
	screen, err := s.botScreen(ctx, ref)
	if errors.Is(err, errNeverStarted) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t, err := s.leases.Current(ctx, screen)
	if errors.Is(err, computer.ErrNoLease) {
		return nil, nil
	}
	return t, mapErr(err)
}

// TakeBot gives viewer connection viewer of principal the control lease
// of bot ref's computer: the bot's waiting request, or a takeover of
// principal's own.
func (s *Service) TakeBot(ctx context.Context, principal, ref, viewer string) (*Takeover, error) {
	if viewer == "" {
		return nil, &service.BadRequest{Msg: "viewer is required: the id of the desktop connection that takes control"}
	}
	screen, err := s.botScreen(ctx, ref)
	if err != nil {
		return nil, err
	}
	t, err := s.leases.Take(ctx, screen, viewer, principal)
	return t, mapErr(err)
}

// ReturnBot hands bot ref's computer back: its waiting delivery continues
// with the resume message.
func (s *Service) ReturnBot(ctx context.Context, principal, ref string) (*Takeover, error) {
	screen, err := s.botScreen(ctx, ref)
	if err != nil {
		return nil, err
	}
	t, err := s.leases.Return(ctx, screen, principal)
	return t, mapErr(err)
}

// CancelBot ends bot ref's takeover and cancels the delivery that asked
// for it.
func (s *Service) CancelBot(ctx context.Context, principal, ref string) (*Takeover, error) {
	screen, err := s.botScreen(ctx, ref)
	if err != nil {
		return nil, err
	}
	t, err := s.leases.Cancel(ctx, screen, principal)
	return t, mapErr(err)
}

// AuditLease records a lease's start or end in the vault's trail, like
// the desktop's open and close: a person driving the screen may see or
// type what the vault's logins fill in (ADR 0056).
func (s *Service) AuditLease(ctx context.Context, e LeaseEvent) {
	who := vault.Actor{Principal: e.Actor, SessionID: e.Screen.Session}
	what := ""
	if e.Screen.Computer != "" {
		what = "computer " + e.Screen.Computer
		if e.Screen.Bot != "" {
			what = "bot " + e.Screen.Bot + "'s " + what
		}
	}
	action, reason := vault.ActionDesktopControl, what
	if !e.Started {
		action, reason = vault.ActionDesktopControlEnd, e.Outcome+": "+e.Reason
		if what != "" {
			reason = what + ", " + reason
		}
	}
	_ = s.audit.Record(context.WithoutCancel(ctx), who, action, vault.OutcomeOK, reason)
}

// errNoLeases answers a lease request of a daemon without the hub.
var errNoLeases = &service.Unavailable{Msg: "taking control is not available on this daemon"}

// errNoComputers answers a bot's desktop on a daemon without computers.
var errNoComputers = &service.Unavailable{Msg: "computers cannot run on this daemon: it has no container runtime"}

// errSessionNeverStarted answers a lease request on a session's computer
// that never ran.
var errSessionNeverStarted = &service.Conflict{Msg: "the session's computer has never run; open its desktop first"}

// sessionScreen is session id's desktop as the lease names it: its
// computer, when it has one.
func (s *Service) sessionScreen(ctx context.Context, id string) (computer.Screen, error) {
	if s.leases == nil {
		return computer.Screen{}, errNoLeases
	}
	if s.sessionComputer(ctx, id) {
		c, err := s.computers.Get(ctx, computer.Session(id))
		if err != nil {
			return computer.Screen{}, mapErr(err)
		}
		if c.ID == "" {
			return computer.Screen{}, errSessionNeverStarted
		}
		return computer.ComputerScreen(c), nil
	}
	tgt, err := s.sessions.Desktop(ctx, id)
	if err != nil {
		return computer.Screen{}, mapErr(err)
	}
	return computer.SessionScreen(tgt.SessionID), nil
}

// botComputer returns bot ref, which must have a computer, and its owner.
func (s *Service) botComputer(ctx context.Context, ref string) (*bots.Bot, computer.Owner, error) {
	if s.computers == nil {
		return nil, computer.Owner{}, errNoComputers
	}
	b, err := s.bots.Get(ctx, ref)
	if err != nil {
		return nil, computer.Owner{}, mapErr(err)
	}
	if b.Computer == "" {
		return nil, computer.Owner{}, &service.BadRequest{Msg: fmt.Sprintf(
			"bot %s has no computer; give it a computer profile (icaro bot edit %s --computer <profile>)", b.Name, b.Name)}
	}
	if b.Status == bots.StatusArchived {
		return nil, computer.Owner{}, &service.Conflict{Msg: fmt.Sprintf("bot %s is archived", b.Name)}
	}
	return b, computer.Bot(b.ID), nil
}

// errNeverStarted answers a lease request on a computer that never ran:
// nobody can have asked for it or taken it.
var errNeverStarted = &service.Conflict{Msg: "the bot's computer has never run; open its desktop first"}

// botScreen is bot ref's computer as the lease names it.
func (s *Service) botScreen(ctx context.Context, ref string) (computer.Screen, error) {
	_, owner, err := s.botComputer(ctx, ref)
	if err != nil {
		return computer.Screen{}, err
	}
	if s.leases == nil {
		return computer.Screen{}, errNoLeases
	}
	c, err := s.computers.Get(ctx, owner)
	if err != nil {
		return computer.Screen{}, mapErr(err)
	}
	if c.ID == "" {
		return computer.Screen{}, errNeverStarted
	}
	return computer.ComputerScreen(c), nil
}

// botWhat names a bot's computer in the audit trail.
func botWhat(b *bots.Bot, c *computer.Computer) string {
	return "bot " + b.Name + "'s computer " + c.ID
}

// checkViewer refuses a viewer id that cannot name a connection.
func checkViewer(id string) error {
	if id != "" && !computer.ValidViewerID(id) {
		return &service.BadRequest{Msg: "viewer must be 16 to 64 letters, digits, - or _, drawn at random for each connection"}
	}
	return nil
}

func mapErr(err error) error {
	var inv *session.ErrInvalid
	switch {
	case err == nil:
		return nil
	case errors.Is(err, session.ErrNotFound), errors.Is(err, bots.ErrNotFound), errors.Is(err, computer.ErrNotFound):
		return service.ErrNotFound
	case errors.As(err, &inv):
		return &service.BadRequest{Msg: inv.Msg}
	case errors.Is(err, computer.ErrBadViewer), errors.Is(err, computer.ErrNoComputer):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, computer.ErrNoViewer):
		return &service.Conflict{Msg: err.Error() + "; open the desktop first, and take control from that window"}
	case errors.Is(err, computer.ErrLeaseHeld), errors.Is(err, computer.ErrNoLease):
		return &service.Conflict{Msg: err.Error()}
	case errors.Is(err, computer.ErrUnavailable), errors.Is(err, computer.ErrNoSlot):
		return &service.Unavailable{Msg: err.Error()}
	}
	return err
}
