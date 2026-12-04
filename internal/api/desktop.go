package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/store"
	"icaro/internal/vault"
	"icaro/internal/wsock"
)

// DesktopSessions is what the desktop viewer needs from the session
// manager.
type DesktopSessions interface {
	Desktop(ctx context.Context, id string) (*session.DesktopTarget, error)
	DesktopStream(ctx context.Context, id string, in io.Reader, out io.Writer) error
}

// DesktopAudit records who opened a desktop; the vault's audit trail
// holds it, beside the reads of the logins typed into that browser.
type DesktopAudit interface {
	Record(ctx context.Context, a vault.Actor, action, outcome, reason string) error
}

// desktopRelayWait is how long a closed viewer waits for the relay in the
// container to end before cancelling it.
var desktopRelayWait = 5 * time.Second

// RegisterDesktop adds the session desktop viewer (ADR 0044): a WebSocket
// carrying the session's VNC stream. It needs write scope, because the
// viewer can type into the session's browser.
func RegisterDesktop(s *Server, sessions DesktopSessions, audit DesktopAudit) {
	s.mux.Handle("GET /api/v1/sessions/{id}/desktop", s.auth(store.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		// Browsers apply no same-origin policy to WebSockets, and this
		// GET carries no CSRF header: refuse another site's page here.
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				s.writeError(w, fmt.Errorf("%w: cross-origin request from %q", service.ErrForbidden, o))
				return
			}
		}
		if !wsock.IsUpgrade(r) {
			s.writeError(w, &service.BadRequest{Msg: "the desktop is a WebSocket; open it from the session's desktop page"})
			return
		}
		id := r.PathValue("id")
		tgt, err := sessions.Desktop(r.Context(), id)
		if err != nil {
			s.writeError(w, sessionErr(err))
			return
		}
		who := vault.Actor{Principal: actor(r), SessionID: tgt.SessionID, Profile: tgt.Profile}
		// The open is recorded before a byte of the screen is sent; with
		// no record there is no view.
		if err := audit.Record(r.Context(), who, vault.ActionDesktop, vault.OutcomeOK, ""); err != nil {
			s.writeError(w, fmt.Errorf("audit the desktop open: %w", err))
			return
		}
		conn, err := wsock.Accept(w, r, "binary")
		if err != nil {
			_ = audit.Record(context.WithoutCancel(r.Context()), who, vault.ActionDesktopClose, vault.OutcomeError, err.Error())
			s.writeError(w, &service.BadRequest{Msg: err.Error()})
			return
		}
		started := time.Now()
		err = bridgeDesktop(r.Context(), conn, sessions, id)
		outcome, reason := vault.OutcomeOK, "open "+time.Since(started).Round(time.Second).String()
		if err != nil {
			outcome, reason = vault.OutcomeError, reason+": "+err.Error()
		}
		_ = audit.Record(context.WithoutCancel(r.Context()), who, vault.ActionDesktopClose, outcome, reason)
	}))
}

// bridgeDesktop copies the WebSocket to and from the session's relay.
func bridgeDesktop(ctx context.Context, conn *wsock.Conn, sessions DesktopSessions, id string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	relayed := make(chan error, 1)
	go func() {
		err := sessions.DesktopStream(ctx, id, inR, outW)
		_ = outW.CloseWithError(err)
		_ = inR.Close()
		relayed <- err
	}()
	err := conn.Bridge(ctx, inW, outR)
	// The viewer's end closes the relay's input, which ends it.
	_ = inW.Close()
	var relayErr error
	select {
	case relayErr = <-relayed:
	case <-time.After(desktopRelayWait):
		cancel()
		relayErr = <-relayed
	}
	if err == nil && relayErr != nil && !errors.Is(relayErr, context.Canceled) {
		err = relayErr
	}
	return err
}
