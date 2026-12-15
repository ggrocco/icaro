// Package desktopsvc is the service layer of the session desktop viewer
// (ADR 0050, ADR 0045): it finds the session's desktop, audits every open
// and close in the vault's trail, and relays the screen.
package desktopsvc

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/vault"
)

// Sessions is what the viewer needs of session.Manager.
type Sessions interface {
	Desktop(ctx context.Context, id string) (*session.DesktopTarget, error)
	DesktopStream(ctx context.Context, id string, in io.Reader, out io.Writer) error
}

// Audit records desktop opens and closes (vault.Service).
type Audit interface {
	Record(ctx context.Context, a vault.Actor, action, outcome, reason string) error
}

// Service serves session desktops.
type Service struct {
	sessions Sessions
	audit    Audit
	open     atomic.Int64 // views not yet closed
}

// New returns the service.
func New(sessions Sessions, audit Audit) *Service { return &Service{sessions: sessions, audit: audit} }

// View is one open desktop view.
type View struct {
	s       *Service
	id      string
	who     vault.Actor
	started time.Time
	closed  atomic.Bool
}

// Open finds session id's desktop and records principal opening it. With
// no record there is no view: an audit failure is returned.
func (s *Service) Open(ctx context.Context, principal, id string) (*View, error) {
	tgt, err := s.sessions.Desktop(ctx, id)
	if err != nil {
		return nil, mapErr(err)
	}
	who := vault.Actor{Principal: principal, SessionID: tgt.SessionID, Profile: tgt.Profile}
	if err := s.audit.Record(ctx, who, vault.ActionDesktop, vault.OutcomeOK, ""); err != nil {
		return nil, errors.Join(errors.New("audit the desktop open"), err)
	}
	s.open.Add(1)
	return &View{s: s, id: tgt.SessionID, who: who, started: time.Now()}, nil
}

// Viewers returns how many desktop views are open: an automatic update
// waits for them to close (ADR 0060).
func (s *Service) Viewers() int { return int(s.open.Load()) }

// Stream relays the session's screen: in carries the viewer's input, out
// the screen, until either ends.
func (v *View) Stream(ctx context.Context, in io.Reader, out io.Writer) error {
	return v.s.sessions.DesktopStream(ctx, v.id, in, out)
}

// Close records the view ending, with err when it ended in one.
func (v *View) Close(ctx context.Context, err error) {
	if v.closed.CompareAndSwap(false, true) {
		v.s.open.Add(-1)
	}
	outcome, reason := vault.OutcomeOK, "open "+time.Since(v.started).Round(time.Second).String()
	if err != nil {
		outcome, reason = vault.OutcomeError, reason+": "+err.Error()
	}
	_ = v.s.audit.Record(context.WithoutCancel(ctx), v.who, vault.ActionDesktopClose, outcome, reason)
}

func mapErr(err error) error {
	var inv *session.ErrInvalid
	switch {
	case errors.Is(err, session.ErrNotFound):
		return service.ErrNotFound
	case errors.As(err, &inv):
		return &service.BadRequest{Msg: inv.Msg}
	}
	return err
}
