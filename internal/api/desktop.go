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

// RegisterDesktop adds the desktop viewer (ADR 0050, ADR 0056): a
// WebSocket carrying the VNC stream of a session's desktop or a bot's
// computer, and the control lease that lets one viewer connection type
// into it. They need write scope, because the viewer can drive the
// browser; reading a bot's takeover needs read scope.
func RegisterDesktop(s *Server, d *desktopsvc.Service) {
	s.mux.Handle("GET /api/v1/sessions/{id}/desktop", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		s.serveDesktop(w, r, func() (*desktopsvc.View, error) {
			return d.Open(r.Context(), actor(r), r.PathValue("id"), r.URL.Query().Get("viewer"))
		})
	}))
	s.mux.Handle("POST /api/v1/sessions/{id}/desktop/control", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		var in viewerRequest
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		s.writeTakeover(w)(d.TakeSession(r.Context(), actor(r), r.PathValue("id"), in.Viewer))
	}))
	s.mux.Handle("DELETE /api/v1/sessions/{id}/desktop/control", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		s.writeTakeover(w)(d.ReleaseSession(r.Context(), actor(r), r.PathValue("id")))
	}))

	// A bot's computer (ADR 0056): opening its desktop starts it. A bot's
	// browser_handoff waits as a requested takeover; a person takes it,
	// then returns it (the bot continues) or cancels it (the delivery
	// that asked is cancelled).
	s.mux.Handle("GET /api/v1/bots/{name}/computer/desktop", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		s.serveDesktop(w, r, func() (*desktopsvc.View, error) {
			return d.OpenBot(r.Context(), actor(r), r.PathValue("name"), r.URL.Query().Get("viewer"))
		})
	}))
	s.mux.Handle("GET /api/v1/bots/{name}/computer/takeover", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		t, err := d.BotTakeover(r.Context(), r.PathValue("name"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"takeover": t})
	}))
	s.mux.Handle("POST /api/v1/bots/{name}/computer/takeover", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		var in viewerRequest
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		s.writeTakeover(w)(d.TakeBot(r.Context(), actor(r), r.PathValue("name"), in.Viewer))
	}))
	s.mux.Handle("POST /api/v1/bots/{name}/computer/takeover/return", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		s.writeTakeover(w)(d.ReturnBot(r.Context(), actor(r), r.PathValue("name")))
	}))
	s.mux.Handle("POST /api/v1/bots/{name}/computer/takeover/cancel", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		s.writeTakeover(w)(d.CancelBot(r.Context(), actor(r), r.PathValue("name")))
	}))
}

// viewerRequest names the viewer connection that takes control.
type viewerRequest struct {
	Viewer string `json:"viewer"`
}

// writeTakeover writes a lease call's result.
func (s *Server) writeTakeover(w http.ResponseWriter) func(*desktopsvc.Takeover, error) {
	return func(t *desktopsvc.Takeover, err error) {
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, t)
	}
}

// serveDesktop upgrades r to the desktop's WebSocket and relays the view
// open returns.
func (s *Server) serveDesktop(w http.ResponseWriter, r *http.Request, open func() (*desktopsvc.View, error)) {
	// Browsers apply no same-origin policy to WebSockets, and this GET
	// carries no CSRF header: refuse another site's page here.
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			s.writeError(w, fmt.Errorf("%w: cross-origin request from %q", service.ErrForbidden, o))
			return
		}
	}
	if !wsock.IsUpgrade(r) {
		s.writeError(w, &service.BadRequest{Msg: "the desktop is a WebSocket; open it from the desktop page"})
		return
	}
	// The open is recorded before a byte of the screen is sent; with no
	// record there is no view.
	view, err := open()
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
