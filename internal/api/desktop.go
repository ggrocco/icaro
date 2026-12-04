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
	"icaro/internal/service/desktopsvc"
	"icaro/internal/wsock"
)

// desktopStream relays one view's screen (desktopsvc.View).
type desktopStream interface {
	Stream(ctx context.Context, in io.Reader, out io.Writer) error
}

// desktopRelayWait is how long a closed viewer waits for the relay in the
// container to end before cancelling it.
var desktopRelayWait = 5 * time.Second

// RegisterDesktop adds the session desktop viewer (ADR 0048): a WebSocket
// carrying the session's VNC stream. It needs write scope, because the
// viewer can type into the session's browser.
func RegisterDesktop(s *Server, d *desktopsvc.Service) {
	s.mux.Handle("GET /api/v1/sessions/{id}/desktop", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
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
		// The open is recorded before a byte of the screen is sent; with
		// no record there is no view.
		view, err := d.Open(r.Context(), actor(r), r.PathValue("id"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		conn, err := wsock.Accept(w, r, "binary")
		if err != nil {
			view.Close(r.Context(), err)
			s.writeError(w, &service.BadRequest{Msg: err.Error()})
			return
		}
		view.Close(r.Context(), bridgeDesktop(r.Context(), conn, view))
	}))
}

// bridgeDesktop copies the WebSocket to and from the session's relay.
func bridgeDesktop(ctx context.Context, conn *wsock.Conn, view desktopStream) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	relayed := make(chan error, 1)
	go func() {
		err := view.Stream(ctx, inR, outW)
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
