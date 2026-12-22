package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"icaro/internal/api"
)

// uiReopenFile, in the run directory, asks the next daemon to open the UI
// listener at start: an update handoff writes it when the listener is
// open, so a browser that clicked Install now reconnects to the new
// daemon, or to the old one after a rollback. It counts only for
// uiReopenWithin, which covers the watcher's wait and its rollback.
const (
	uiReopenFile   = "ui-reopen"
	uiReopenWithin = 3 * time.Minute
)

// uiWait is how long a call waits for the listener's goroutine.
var uiWait = 5 * time.Second

// A reopen after a handoff retries while the port is still held: the
// daemon it replaces may still be closing its listener, and a closed
// listener frees its port only once its Accept returns, which can lag
// under load. uiReopenTries attempts, uiReopenBackoff apart.
var (
	uiReopenTries   = 50
	uiReopenBackoff = 100 * time.Millisecond
)

func init() {
	RegisterWirer(75, "ui", func(_ context.Context, a *App) error {
		ui := &uiListener{addr: a.Cfg.Daemon.UIListen, handler: a.Handler, log: a, reqs: make(chan chan uiResult), keep: make(chan chan error),
			connContext: ConnContext, reopen: filepath.Join(a.Layout.RunDir(), uiReopenFile), now: time.Now}
		if a.Cfg.Daemon.UITrustLoopback {
			ui.connContext = api.TrustLoopbackConnContext
			a.Log.Warn("daemon.ui_trust_loopback is on: the UI listener needs no sign-in, so every process and user on this machine can use it", "addr", a.Cfg.Daemon.UIListen)
		}
		a.API.RegisterUI(api.UIOptions{Open: ui.Open, TrustLoopback: a.Cfg.Daemon.UITrustLoopback})
		uiOpeners.Store(a, ui.Open)
		a.Add(ui)
		a.ui = ui
		return nil
	})
}

// uiOpeners holds each App's UI listener Open, for the GitHub App setup's
// redirect when the daemon has no public URL.
var uiOpeners sync.Map // *App -> func() (string, error)

// openUI opens the App's UI listener and returns its URL.
func openUI(a *App) (string, error) {
	if v, ok := uiOpeners.Load(a); ok {
		return v.(func() (string, error))()
	}
	return "", errors.New("the UI listener is not wired")
}

type uiResult struct {
	url string
	err error
}

// uiListener owns the loopback UI listener (ADR 0023). It is started on
// the first `icaro ui`, not at boot, so no TCP port is open by default.
// One goroutine owns the server; Open talks to it over a channel.
type uiListener struct {
	addr    string
	handler func() http.Handler
	log     *App
	reqs    chan chan uiResult
	keep    chan chan error
	// reopen is the uiReopenFile path; empty turns reopening off.
	reopen string
	now    func() time.Time
	// connContext marks connections; api.TrustLoopbackConnContext under
	// daemon.ui_trust_loopback (ADR 0034).
	connContext func(context.Context, net.Conn) context.Context
}

func (u *uiListener) Name() string { return "ui" }

// Open starts the listener if needed and returns its base URL.
func (u *uiListener) Open() (string, error) {
	if u.addr == "" {
		return "", errors.New("daemon.ui_listen is empty; set it to a loopback address such as 127.0.0.1:8787")
	}
	reply := make(chan uiResult, 1)
	select {
	case u.reqs <- reply:
	case <-time.After(uiWait):
		return "", errors.New("ui listener is not running")
	}
	r := <-reply
	return r.url, r.err
}

// KeepOpen asks the next daemon to open the listener too, if it is open
// now. The update handoff calls it just before the daemon exits.
func (u *uiListener) KeepOpen() error {
	reply := make(chan error, 1)
	select {
	case u.keep <- reply:
	case <-time.After(uiWait):
		return errors.New("ui listener is not running")
	}
	return <-reply
}

func (u *uiListener) Run(ctx context.Context) error {
	var srv *http.Server
	var ln net.Listener
	var url string
	open := func() (string, error) {
		if srv != nil {
			return url, nil
		}
		l, err := net.Listen("tcp", u.addr)
		if err != nil {
			return "", fmt.Errorf("open UI listener on %s: %w", u.addr, err)
		}
		srv = &http.Server{
			Handler:           u.handler(),
			ReadHeaderTimeout: 10 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
			ConnContext:       u.connContext,
		}
		ln = l
		go func(s *http.Server) {
			if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				u.log.Log.Error("ui listener", "err", err)
			}
		}(srv)
		url = "http://" + l.Addr().String()
		u.log.Log.Info("ui listening", "url", url)
		return url, nil
	}
	if u.reopenAsked() {
		for try := 1; ; try++ {
			_, err := open()
			if err == nil {
				break
			}
			if try >= uiReopenTries {
				u.log.Log.Warn("ui listener not reopened after the update", "err", err, "tries", try)
				break
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(uiReopenBackoff):
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			if srv != nil {
				sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = srv.Shutdown(sctx)
				cancel()
				// Shutdown closes only the listeners Serve has taken; when
				// Serve has not started yet, it would close this one after
				// Run returns, and the next daemon could not bind the port.
				_ = ln.Close()
			}
			return nil
		case reply := <-u.reqs:
			got, err := open()
			reply <- uiResult{url: got, err: err}
		case reply := <-u.keep:
			var err error
			if srv != nil && u.reopen != "" {
				err = os.WriteFile(u.reopen, []byte(u.now().UTC().Format(time.RFC3339)), 0o600)
			}
			reply <- err
		}
	}
}

// reopenAsked reports whether a recent handoff asked this daemon to open
// the listener at start. A stale request is removed.
func (u *uiListener) reopenAsked() bool {
	if u.reopen == "" || u.addr == "" {
		return false
	}
	b, err := os.ReadFile(u.reopen)
	if err != nil {
		return false
	}
	at, err := time.Parse(time.RFC3339, string(b))
	if err == nil && u.now().Sub(at) < uiReopenWithin {
		return true
	}
	_ = os.Remove(u.reopen)
	return false
}
