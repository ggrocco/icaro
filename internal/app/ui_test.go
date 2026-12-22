package app

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startUI(t *testing.T, addr string) (*uiListener, context.CancelFunc, chan error) {
	t.Helper()
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ui") })
	u := &uiListener{addr: addr, handler: func() http.Handler { return h }, log: &App{Log: discardLog()}, reqs: make(chan chan uiResult)}
	if u.Name() != "ui" {
		t.Errorf("Name = %q", u.Name())
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- u.Run(ctx) }()
	return u, cancel, done
}

func TestUIListenerOpensOnDemandOnce(t *testing.T) {
	u, cancel, done := startUI(t, "127.0.0.1:0")
	url, err := u.Open()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("url = %q", url)
	}
	// A second Open reuses the running listener.
	again, err := u.Open()
	if err != nil || again != url {
		t.Fatalf("second Open = %q, %v; want %q", again, err, url)
	}
	res, err := httpGet(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(body) != "ui" {
		t.Errorf("body = %q", body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	// The server is shut down with the daemon.
	if res, err := httpGet(url); err == nil {
		_ = res.Body.Close()
		t.Error("listener still serving after shutdown")
	}
}

func httpGet(url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func TestUIListenerErrors(t *testing.T) {
	u := &uiListener{}
	if _, err := u.Open(); err == nil || !strings.Contains(err.Error(), "daemon.ui_listen is empty") {
		t.Errorf("empty addr: %v", err)
	}

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	u, cancel, done := startUI(t, busy.Addr().String())
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	if _, err := u.Open(); err == nil || !strings.Contains(err.Error(), "open UI listener on") {
		t.Errorf("port in use: %v", err)
	}
	// A failed open leaves the listener able to try again.
	if _, err := u.Open(); err == nil {
		t.Error("second open on a busy port succeeded")
	}
}

func TestHandlerTrustsOnlyTheUnixSocket(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), nil)
	get := func(ctx context.Context, query ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/usage"+strings.Join(query, ""), nil)
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		return rec
	}
	// The usage route is wired, and a Unix-socket connection is the
	// trusted local principal.
	if rec := get(connCtx(t, "unix")); rec.Code != http.StatusOK {
		t.Fatalf("over the socket: %d %s", rec.Code, rec.Body.String())
	}
	// A bad since is the caller's mistake, not a daemon failure.
	if rec := get(connCtx(t, "unix"), "?since=yesterday"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad since: %d %s", rec.Code, rec.Body.String())
	}
	// TCP needs a token.
	if rec := get(connCtx(t, "tcp")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("over TCP without a token: %d %s", rec.Code, rec.Body.String())
	}
}

// connCtx is the request context ConnContext gives a real connection of
// the given network.
func connCtx(t *testing.T, network string) context.Context {
	t.Helper()
	addr := "127.0.0.1:0"
	if network == "unix" {
		addr = filepath.Join(shortDir(t), "c.sock")
	}
	ln, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	c, err := net.Dial(network, ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if s, ok := <-accepted; ok {
		t.Cleanup(func() { _ = s.Close() })
	}
	return ConnContext(context.Background(), c)
}

// startReopenUI runs a listener that keeps its reopen request in dir.
func startReopenUI(t *testing.T, addr, dir string, now time.Time) (*uiListener, func()) {
	t.Helper()
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ui") })
	u := &uiListener{addr: addr, handler: func() http.Handler { return h }, log: &App{Log: discardLog()},
		reqs: make(chan chan uiResult), keep: make(chan chan error), reopen: filepath.Join(dir, uiReopenFile), now: func() time.Time { return now }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- u.Run(ctx) }()
	return u, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}
}

// Regression: a reopen that finds the port still held, as when the
// daemon it replaces has not let go of it yet, retries until it is free.
func TestUIListenerReopenWaitsForThePort(t *testing.T) {
	defer func(n int, d time.Duration) { uiReopenTries, uiReopenBackoff = n, d }(uiReopenTries, uiReopenBackoff)
	uiReopenTries, uiReopenBackoff = 100, 10*time.Millisecond
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := os.WriteFile(filepath.Join(dir, uiReopenFile), []byte(now.Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := fixedLoopback(t)
	held, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, stop := startReopenUI(t, addr, dir, now.Add(time.Minute))
	defer stop()
	time.Sleep(50 * time.Millisecond)
	_ = held.Close()
	waitServing(t, "http://"+addr)
}

// A stop during the retries ends Run at once.
func TestUIListenerReopenStops(t *testing.T) {
	defer func(n int, d time.Duration) { uiReopenTries, uiReopenBackoff = n, d }(uiReopenTries, uiReopenBackoff)
	uiReopenTries, uiReopenBackoff = 1000, time.Hour
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := os.WriteFile(filepath.Join(dir, uiReopenFile), []byte(now.Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := fixedLoopback(t)
	held, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	_, stop := startReopenUI(t, addr, dir, now.Add(time.Minute))
	time.Sleep(20 * time.Millisecond)
	stop()
}

func TestUIListenerReopensAfterAHandoff(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	marker := filepath.Join(dir, uiReopenFile)

	// Closed: a handoff asks for nothing. The listener's port is reused
	// by the next daemon, so it is outside the ephemeral range, which an
	// outbound connection of another test could take in between.
	u, stop := startReopenUI(t, fixedLoopback(t), dir, now)
	if err := u.KeepOpen(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a closed listener left a request: %v", err)
	}
	// Open: the handoff asks the next daemon to open it at start.
	url, err := u.Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := u.KeepOpen(); err != nil {
		t.Fatal(err)
	}
	stop()
	addr := strings.TrimPrefix(url, "http://")
	next, stop := startReopenUI(t, addr, dir, now.Add(time.Minute))
	waitServing(t, url)
	if got, err := next.Open(); err != nil || got != url {
		t.Fatalf("Open after a reopen = %q, %v", got, err)
	}
	stop()
	// The request stays for a rollback daemon, until it is stale.
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	_, stop = startReopenUI(t, addr, dir, now.Add(uiReopenWithin))
	stop()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a stale request was kept: %v", err)
	}
	// A broken request is dropped too.
	if err := os.WriteFile(marker, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stop = startReopenUI(t, addr, dir, now)
	stop()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a broken request was kept: %v", err)
	}
}

func TestUIListenerReopenFailures(t *testing.T) {
	defer func(n int, d time.Duration) { uiReopenTries, uiReopenBackoff = n, d }(uiReopenTries, uiReopenBackoff)
	uiReopenTries, uiReopenBackoff = 2, time.Millisecond
	dir := t.TempDir()
	now := time.Now()
	if err := os.WriteFile(filepath.Join(dir, uiReopenFile), []byte(now.UTC().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	// A busy port is logged; the daemon starts anyway.
	u, stop := startReopenUI(t, busy.Addr().String(), dir, now)
	if _, err := u.Open(); err == nil {
		t.Error("open on a busy port succeeded")
	}
	stop()
	// An unwritable run directory fails the request.
	u, stop = startReopenUI(t, "127.0.0.1:0", filepath.Join(dir, "missing"), now)
	if _, err := u.Open(); err != nil {
		t.Fatal(err)
	}
	if err := u.KeepOpen(); err == nil {
		t.Error("a request in a missing directory succeeded")
	}
	stop()
	// No listener running: KeepOpen gives up, and keepUIOpen only logs.
	idle := &uiListener{keep: make(chan chan error)}
	defer func(w time.Duration) { uiWait = w }(uiWait)
	uiWait = 10 * time.Millisecond
	if err := idle.KeepOpen(); err == nil {
		t.Error("KeepOpen without Run succeeded")
	}
	keepUIOpen(&App{Log: discardLog()})
	keepUIOpen(&App{Log: discardLog(), ui: idle})
}

// fixedLoopback returns a free loopback address whose port is below the
// usual ephemeral range (32768 and up on Linux, 49152 on macOS and
// Windows): the kernel never hands it to an outbound connection.
func fixedLoopback(t *testing.T) string {
	t.Helper()
	for i := 0; i < 200; i++ {
		addr := fmt.Sprintf("127.0.0.1:%d", 20000+rand.IntN(10000)) //nolint:gosec // a test port
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			_ = ln.Close()
			return addr
		}
	}
	t.Fatal("no free loopback port between 20000 and 30000")
	return ""
}

func waitServing(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := httpGet(url)
		if err == nil {
			_ = res.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is not served: %v", url, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestUIListenerFreesItsPortOnStop is a regression test: Run returned
// before the listener was closed when it stopped right after opening
// (Serve had not started, so Shutdown had no listener to close), and the
// next daemon could not bind the port.
func TestUIListenerFreesItsPortOnStop(t *testing.T) {
	addr := fixedLoopback(t)
	for i := 0; i < 200; i++ {
		u, stop := startReopenUI(t, addr, t.TempDir(), time.Now())
		if _, err := u.Open(); err != nil {
			t.Fatal(err)
		}
		stop()
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("round %d: the stopped listener still holds its port: %v", i, err)
		}
		_ = ln.Close()
	}
}
