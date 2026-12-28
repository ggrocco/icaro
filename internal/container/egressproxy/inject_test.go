package egressproxy

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDaemon serves h on a Unix socket, as the daemon's injector does.
func fakeDaemon(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "egi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "inject.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

func TestForwarderRelaysToTheDaemon(t *testing.T) {
	release := make(chan struct{})
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Like the daemon, which forwards the request to the provider,
		// read it before answering. An upstream that answers and closes
		// first makes the relay's late body write fail, and the transport
		// then drops the response it was still reading.
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Seen-Path", r.URL.RequestURI())
		w.Header().Set("X-Seen-Key", r.Header.Get("X-Api-Key"))
		w.Header().Set("X-Seen-Proxy-Auth", r.Header.Get("Proxy-Authorization"))
		_, _ = io.WriteString(w, "event: one\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "event: two\n\n")
	}))
	relay := httptest.NewServer(NewForwarder(sock, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer relay.Close()

	req, _ := http.NewRequest("POST", relay.URL+"/anthropic/v1/messages?beta=true", strings.NewReader("{}"))
	req.Header.Set("X-Api-Key", "icaro-injected.S.t")
	req.Header.Set("Proxy-Authorization", "Basic x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Header.Get("X-Seen-Path") != "/anthropic/v1/messages?beta=true" || resp.Header.Get("X-Seen-Key") != "icaro-injected.S.t" {
		t.Fatalf("the relay must pass the request through unchanged: %v", resp.Header)
	}
	if resp.Header.Get("X-Seen-Proxy-Auth") != "" {
		t.Fatal("proxy credentials must not reach the daemon")
	}
	rd := bufio.NewReader(resp.Body)
	got := make(chan string, 1)
	go func() { l, _ := rd.ReadString('\n'); got <- l }()
	select {
	case l := <-got:
		if l != "event: one\n" {
			t.Fatal(l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay buffered the event stream")
	}
	close(release)
	rest, _ := io.ReadAll(rd)
	if !strings.Contains(string(rest), "event: two") {
		t.Fatalf("%q", rest)
	}
}

func TestForwarderRefusals(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	relay := httptest.NewServer(NewForwarder(sock, nil))
	defer relay.Close()
	for path, want := range map[string]int{"/openai/v1/responses": 204, "/": 404, "/v1/messages": 404, "/anthropicx/v1": 404} {
		resp, err := http.Post(relay.URL+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	// CONNECT is not proxied here.
	conn, err := net.Dial("tcp", relay.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "CONNECT api.anthropic.com:443 HTTP/1.1\r\nHost: api.anthropic.com:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("%v %v", resp, err)
	}
	// The daemon is down: 502, not a hang.
	down := httptest.NewServer(NewForwarder(filepath.Join(t.TempDir(), "missing.sock"), nil))
	defer down.Close()
	r2, err := http.Post(down.URL+"/anthropic/v1/messages", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusBadGateway {
		t.Fatal(r2.StatusCode)
	}
}

func TestServeWithInjection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	p := newProxy(t, nil)
	go func() {
		done <- ServeWithInjection(ctx, "127.0.0.1:0", p, "127.0.0.1:0", NewForwarder("/nonexistent", nil))
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A listener that cannot start stops both.
	if err := ServeWithInjection(context.Background(), "127.0.0.1:0", newProxy(t, nil), "256.0.0.1:0", NewForwarder("/x", nil)); err == nil {
		t.Fatal("a bad injection address must fail")
	}
}

// TestGHLocalRoute: gh's development host reaches the relay as
// /github/api, with its token for the daemon to check, and nothing else.
func TestGHLocalRoute(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen", r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusTeapot)
	}))
	p := newProxy(t, nil)
	p.Relay = NewForwarder(sock, nil)
	srv := httptest.NewServer(p)
	defer srv.Close()
	proxyURL, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	req, _ := http.NewRequest("POST", "http://API.github.localhost/repos/acme/app/pulls?x=1", strings.NewReader("{}"))
	req.Header.Set("Authorization", "token icaro-injected.gh-G.s")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot || resp.Header.Get("X-Seen") != "POST /github/api/repos/acme/app/pulls?x=1 token icaro-injected.gh-G.s" {
		t.Fatal(resp.StatusCode, resp.Header.Get("X-Seen"))
	}
	esc, _ := client.Get("http://api.github.localhost/repos/acme/a%2Fb")
	_ = esc.Body.Close()
	if !strings.Contains(esc.Header.Get("X-Seen"), "/github/api/repos/acme/a%2Fb") {
		t.Fatal("an escaped path reaches the relay as sent, for it to refuse:", esc.Header.Get("X-Seen"))
	}
	for _, u := range []string{"http://api.github.localhost:8080/repos/acme/app"} {
		r2, err := client.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		_ = r2.Body.Close()
		if r2.StatusCode != http.StatusForbidden {
			t.Fatal(u, r2.StatusCode)
		}
	}
	p.Relay = nil
	r3, err := client.Get("http://api.github.localhost/repos/acme/app")
	if err != nil {
		t.Fatal(err)
	}
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusForbidden {
		t.Fatal("no relay, no route:", r3.StatusCode)
	}
}
