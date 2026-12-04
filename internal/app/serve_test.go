package app

import (
	"context"
	"errors"
	"icaro/internal/config"
	"icaro/internal/daemon"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSocketHandlerPprofOnlyWhenEnabled(t *testing.T) {
	app := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	for _, tc := range []struct {
		on   bool
		path string
		want int
	}{
		{false, "/debug/pprof/", http.StatusTeapot},
		{true, "/debug/pprof/", http.StatusOK},
		{true, "/api/v1/runs", http.StatusTeapot},
	} {
		rec := httptest.NewRecorder()
		socketHandler(app, tc.on).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.want {
			t.Fatalf("pprof=%v %s = %d, want %d", tc.on, tc.path, rec.Code, tc.want)
		}
	}
}

// serveTestConfig is a fresh home whose Docker engine is unreachable, so
// the Docker-gated components wait and the API still answers.
func serveTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := testConfig(t, "unix://"+filepath.Join(shortDir(t), "no-docker.sock"))
	return cfg
}

// startServe runs Serve until the test ends and waits for the socket.
func startServe(t *testing.T, cfg *config.Config, log *slog.Logger) (cancel func() error) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg, log) }()
	deadline := time.Now().Add(10 * time.Second)
	for daemon.Ping(context.Background(), cfg.Layout()) != nil {
		select {
		case err := <-done:
			stop()
			t.Fatalf("Serve exited: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatal("daemon did not answer")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var once bool
	cancel = func() error {
		if once {
			return nil
		}
		once = true
		stop()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			return errors.New("Serve did not stop")
		}
	}
	t.Cleanup(func() { _ = cancel() })
	return cancel
}

func TestServeSocketTCPAndPprof(t *testing.T) {
	cfg := serveTestConfig(t)
	cfg.Daemon.Listen, cfg.Daemon.Pprof = "127.0.0.1:0", true
	stop := startServe(t, cfg, discardLog())

	resp, err := daemon.HTTPClient(cfg.Layout(), 0).Get(daemon.SocketBaseURL + "/debug/pprof/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("pprof on the socket: %s", resp.Status)
	}
	// A second daemon for the same home is refused by the lock.
	var already *daemon.AlreadyRunningError
	if err := Serve(context.Background(), cfg, discardLog()); !errors.As(err, &already) {
		t.Errorf("second Serve: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestServeRemoteListenWarns(t *testing.T) {
	cfg := serveTestConfig(t)
	cfg.Daemon.Listen, cfg.Daemon.AllowRemote = "0.0.0.0:0", true
	var logs strings.Builder
	logCh := make(chan string, 1)
	stop := startServe(t, cfg, slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, ch: logCh}, nil)))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if out := <-logCh; !strings.Contains(out, "daemon.listen is not loopback") {
		t.Errorf("no warning for a remote listener:\n%s", out)
	}
}

func TestServeFailsOnABadTCPAddress(t *testing.T) {
	cfg := serveTestConfig(t)
	cfg.Daemon.Listen = "256.0.0.1:1"
	if err := Serve(context.Background(), cfg, discardLog()); err == nil || !strings.Contains(err.Error(), "listen 256.0.0.1:1") {
		t.Fatalf("Serve: %v", err)
	}
}

func TestServeReportsABrokenHome(t *testing.T) {
	cfg := serveTestConfig(t)
	cfg.Home = filepath.Join(cfg.Home, "file")
	if err := os.WriteFile(cfg.Home, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Serve(context.Background(), cfg, discardLog()); err == nil {
		t.Fatal("Serve started with a home that is a file")
	}
}

// lockedWriter hands what was written so far to ch when Serve logs its
// shutdown (the logger writes from Serve's goroutine), without blocking.
type lockedWriter struct {
	w  *strings.Builder
	ch chan string
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	n, err := l.w.Write(p)
	if strings.Contains(string(p), "shutting down") {
		select {
		case l.ch <- l.w.String():
		default:
		}
	}
	return n, err
}
