package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"time"

	"icaro/internal/config"
	"icaro/internal/daemon"
	"icaro/internal/update"
)

// Serve runs the daemon until ctx ends: it holds the single-daemon lock
// (ADR 0001), builds the App, serves its handler on the Unix socket (and
// on TCP when daemon.listen is set), and runs the components. `icaro
// serve` calls it; so do the CLI's tests, which start a real daemon.
func Serve(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	inst, err := daemon.Acquire(cfg.Layout())
	if err != nil {
		return err
	}
	defer func() { _ = inst.Close() }()

	a, err := New(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 4)

	unixLn, err := inst.ListenUnix()
	if err != nil {
		return err
	}
	handler := a.Handler()
	servers := []*http.Server{newHTTPServer(socketHandler(handler, cfg.Daemon.Pprof), runCtx)}
	go serve(servers[0], unixLn, errCh)
	log.Info("daemon listening", "socket", cfg.Layout().Socket(), "pid", os.Getpid())

	if cfg.Daemon.Listen != "" {
		tcpLn, err := net.Listen("tcp", cfg.Daemon.Listen)
		if err != nil {
			return fmt.Errorf("listen %s: %w", cfg.Daemon.Listen, err)
		}
		srv := newHTTPServer(handler, runCtx)
		servers = append(servers, srv)
		go serve(srv, tcpLn, errCh)
		log.Info("daemon listening on TCP (token required)", "addr", tcpLn.Addr().String())
		if cfg.Daemon.RemoteListen() {
			log.Warn("daemon.listen is not loopback: plain HTTP is reachable from the network and tokens cross it in clear; prefer a TLS-terminating reverse proxy in front of 127.0.0.1", "addr", tcpLn.Addr().String())
		}
	}

	go func() { errCh <- a.Run(runCtx) }()

	err = awaitStop(ctx, errCh, log)
	cancel()
	shutdown(servers)
	return err
}

// awaitStop waits until ctx ends or the first value on errCh, and returns
// that value if it is an error. Every other stop is logged as a shutdown.
// An update handoff (update.ErrHandoff) is a clean stop: the daemon exits
// 0, so the service manager does not restart it on the new binary while
// the watcher does (ADR 0060).
// The components return nil as soon as ctx is cancelled, so after a stop
// right after start both cases can be ready by the time the select runs,
// and either may win: the log line cannot belong to one case.
func awaitStop(ctx context.Context, errCh <-chan error, log *slog.Logger) error {
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if errors.Is(err, update.ErrHandoff) {
			log.Info("handing off to the new binary")
			return nil
		}
		if err != nil {
			return err
		}
	}
	log.Info("shutting down")
	return nil
}

func newHTTPServer(h http.Handler, base context.Context) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
		ConnContext:       ConnContext,
	}
}

func serve(srv *http.Server, ln net.Listener, errCh chan<- error) {
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		errCh <- err
	}
}

func shutdown(servers []*http.Server) {
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	for _, s := range servers {
		_ = s.Shutdown(sctx)
	}
}

// socketHandler adds /debug/pprof to the Unix-socket server when enabled.
// The TCP listeners never get it: profiles expose memory contents.
func socketHandler(h http.Handler, withPprof bool) http.Handler {
	if !withPprof {
		return h
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.Handle("/", h)
	return mux
}
