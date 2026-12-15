package egressproxy

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// testResolver answers like DNS for the test hosts: allowed.test and
// denied.test resolve to a public address, the others as named.
type testResolver map[string][]string

func (r testResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := r[host]
	if !ok {
		ips, ok = map[string][]string{"allowed.test": {"93.184.216.34"}, "denied.test": {"93.184.216.35"}}[host]
	}
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}
	return out, nil
}

// newProxy is New for entries the test knows are valid.
func newProxy(t *testing.T, log *slog.Logger, allow ...string) *Proxy {
	t.Helper()
	p, err := New(allow, log)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNew(t *testing.T) {
	if _, err := New([]string{"ok.example", "https://x"}, nil); err == nil || !strings.Contains(err.Error(), "https://x") {
		t.Fatalf("a bad entry is refused, by name: %v", err)
	}
	p, err := New([]string{" Private:Registry.LAN:5000 ", "*.npmjs.org", "[FD00::1]"}, nil)
	if err != nil || p.Allow.String() != "private:registry.lan:5000,*.npmjs.org,[fd00::1]" || p.Log == nil {
		t.Fatalf("entries are kept in canonical form: %v %v", p, err)
	}
}

// TestNewComputer checks a computer's proxy (ADR 0053): "*" reaches any
// public host on the default ports, still through the address guard, and
// stays refused in an agent profile's proxy.
func TestNewComputer(t *testing.T) {
	if _, err := New([]string{"*"}, nil); err == nil {
		t.Fatal("an agent profile's proxy refuses *")
	}
	if _, err := NewComputer([]string{"*:8443"}, nil); err == nil || !strings.Contains(err.Error(), "stands alone") {
		t.Fatalf("* takes no port: %v", err)
	}
	p, err := NewComputer([]string{"*", "private:portal.lan:8443"}, nil)
	if err != nil || p.Allow.String() != "*,private:portal.lan:8443" {
		t.Fatalf("NewComputer: %v %v", p, err)
	}
	p.Resolver = testResolver{"meta.test": {"169.254.169.254"}, "portal.lan": {"10.0.0.7"}}
	dialed := recordDials(p)
	for _, c := range []struct {
		method, target string
		code           int
		body           string
	}{
		{http.MethodConnect, "denied.test:443", http.StatusBadGateway, "upstream closed"},
		{http.MethodGet, "http://allowed.test/", http.StatusBadGateway, "upstream closed"},
		{http.MethodConnect, "portal.lan:8443", http.StatusBadGateway, "upstream closed"},
		// * keeps the default ports and the address guard.
		{http.MethodConnect, "denied.test:22", http.StatusForbidden, "port 22"},
		{http.MethodConnect, "meta.test:443", http.StatusForbidden, "private:meta.test"},
		{http.MethodConnect, "127.0.0.1:443", http.StatusForbidden, "private:127.0.0.1"},
	} {
		if w := serve(p, c.method, c.target); w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Fatalf("%s %s: %d %q", c.method, c.target, w.Code, w.Body.String())
		}
	}
	if want := []string{"93.184.216.35:443", "93.184.216.34:80", "10.0.0.7:8443"}; strings.Join(*dialed, " ") != strings.Join(want, " ") {
		t.Fatalf("dialed %v, want %v", *dialed, want)
	}
}

// serve sends one request straight to p: CONNECT target, or method on
// the absolute URL target.
func serve(p *Proxy, method, target string) *hijackRecorder {
	r := httptest.NewRequest(method, target, nil)
	if method == http.MethodConnect {
		r.Host = target
	}
	w := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	p.ServeHTTP(w, r)
	return w
}

// recordDials makes p's base dial record every address it is asked for
// and fail, so a test sees what the guard let through.
func recordDials(p *Proxy) *[]string {
	dialed := &[]string{}
	p.Dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		*dialed = append(*dialed, addr)
		return nil, errors.New("upstream closed")
	}
	return dialed
}

// TestPortPolicy checks that an entry without a port allows 443 for
// CONNECT and 80 for plain HTTP only, that host:port allows that one port
// for either, and that a refusal names the entry to add (ADR 0058).
func TestPortPolicy(t *testing.T) {
	var logs strings.Builder
	p := newProxy(t, slog.New(slog.NewTextHandler(&logs, nil)), "allowed.test", "alt.test:8443", "private:registry.lan:5000", "*.corp.example")
	p.Resolver = testResolver{"alt.test": {"93.184.216.36"}, "registry.lan": {"192.168.1.20"}, "git.corp.example": {"93.184.216.37"}}
	dialed := recordDials(p)
	for _, c := range []struct{ method, target, entry string }{
		{http.MethodConnect, "allowed.test:22", "allowed.test:22"},
		{http.MethodConnect, "allowed.test:80", "allowed.test:80"},
		{http.MethodConnect, "Allowed.Test.:8443", "allowed.test:8443"},
		{http.MethodConnect, "alt.test:443", "alt.test:443"},
		{http.MethodConnect, "registry.lan:443", "private:registry.lan:443"},
		{http.MethodConnect, "git.corp.example:6443", "git.corp.example:6443"},
		{http.MethodGet, "http://allowed.test:8080/", "allowed.test:8080"},
		{http.MethodGet, "http://allowed.test:443/", "allowed.test:443"},
		{http.MethodGet, "http://alt.test/", "alt.test:80"},
	} {
		w := serve(p, c.method, c.target)
		body := w.Body.String()
		if w.Code != http.StatusForbidden || !strings.Contains(body, "list "+c.entry+" ") || !strings.Contains(body, "only 443 for CONNECT and 80 for plain HTTP") {
			t.Errorf("%s %s: %d %q", c.method, c.target, w.Code, body)
		}
	}
	if len(*dialed) != 0 {
		t.Fatalf("a refused port was dialed: %v", *dialed)
	}
	if !strings.Contains(logs.String(), `msg="egress denied" host=allowed.test port=22 reason="port not listed"`) {
		t.Fatalf("the refusal is logged with its port and reason: %s", logs.String())
	}
	// An unlisted host is still refused as such, whatever the port.
	if w := serve(p, http.MethodConnect, "denied.test:22"); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "port") {
		t.Fatalf("unlisted host: %d %q", w.Code, w.Body.String())
	}

	for _, c := range []struct{ method, target, want string }{
		{http.MethodConnect, "allowed.test:443", "93.184.216.34:443"},
		{http.MethodConnect, "allowed.test:0443", "93.184.216.34:0443"},
		{http.MethodGet, "http://allowed.test/", "93.184.216.34:80"},
		{http.MethodGet, "http://allowed.test:80/", "93.184.216.34:80"},
		{http.MethodConnect, "alt.test:8443", "93.184.216.36:8443"},
		{http.MethodGet, "http://alt.test:8443/", "93.184.216.36:8443"},
		{http.MethodConnect, "registry.lan:5000", "192.168.1.20:5000"},
		{http.MethodConnect, "git.corp.example:443", "93.184.216.37:443"},
	} {
		*dialed = nil
		w := serve(p, c.method, c.target)
		if len(*dialed) != 1 || (*dialed)[0] != c.want || w.Code != http.StatusBadGateway {
			t.Errorf("%s %s: dialed %v, %d %q", c.method, c.target, *dialed, w.Code, w.Body.String())
		}
	}
}

// rebinder answers each lookup with its next answer, as a DNS-rebinding
// name does: public when the proxy first looks, private after.
type rebinder chan []string

func (r rebinder) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	select {
	case ips := <-r:
		return testResolver{host: ips}.LookupIPAddr(context.Background(), host)
	default:
		return nil, &net.DNSError{Err: "no more answers", Name: host}
	}
}

// TestRebinding checks that every connection resolves the name again and
// dials only the address it checked, so a name that turns private after
// a first public answer (metadata, loopback, the Docker bridge gateway)
// is refused without being dialed.
func TestRebinding(t *testing.T) {
	p := newProxy(t, quiet(), "rebind.test")
	answers := rebinder(make(chan []string, 4))
	answers <- []string{"93.184.216.34"}
	answers <- []string{"169.254.169.254"}
	answers <- []string{"127.0.0.1", "::1"}
	answers <- []string{"172.17.0.1"}
	p.Resolver = answers
	dialed := recordDials(p)
	if w := serve(p, http.MethodConnect, "rebind.test:443"); w.Code != http.StatusBadGateway || len(*dialed) != 1 || (*dialed)[0] != "93.184.216.34:443" {
		t.Fatalf("first, public answer: %d %v", w.Code, *dialed)
	}
	for _, c := range []struct{ method, target string }{
		{http.MethodConnect, "rebind.test:443"},
		{http.MethodConnect, "rebind.test:443"},
		{http.MethodGet, "http://rebind.test/"},
	} {
		if w := serve(p, c.method, c.target); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "private:rebind.test") {
			t.Fatalf("%s %s after rebinding: %d %q", c.method, c.target, w.Code, w.Body.String())
		}
	}
	if len(*dialed) != 1 {
		t.Fatalf("a rebound address was dialed: %v", *dialed)
	}
}

// TestDialUpstreamRechecks checks that the upstream dial applies the
// allowlist itself, so the HTTP transport cannot reach what ServeHTTP
// refused.
func TestDialUpstreamRechecks(t *testing.T) {
	p := newProxy(t, quiet(), "allowed.test")
	p.Resolver = testResolver{}
	dialed := recordDials(p)
	for _, addr := range []string{"denied.test:80", "allowed.test:8080", "allowed.test:443", "no-port"} {
		if c, err := p.dialUpstream(context.Background(), "tcp", addr, HTTPPort); err == nil {
			_ = c.Close()
			t.Errorf("%s: dialed", addr)
		}
	}
	if len(*dialed) != 0 {
		t.Fatalf("dialed %v", *dialed)
	}
}

// fixture: an upstream server reachable as allowed.test and denied.test
// via an injected dialer.
func fixture(t *testing.T) (*httptest.Server, *http.Client) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello from "+r.Host) //nolint:gosec // test server, plain text
	}))
	t.Cleanup(up.Close)
	p := newProxy(t, quiet(), "allowed.test")
	p.Resolver = testResolver{}
	upAddr := up.Listener.Addr().String()
	p.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, upAddr)
	}
	ps := httptest.NewServer(p)
	t.Cleanup(ps.Close)
	pu, _ := url.Parse(ps.URL)
	return ps, &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
}

func TestForwardHTTP(t *testing.T) {
	_, c := fixture(t)
	resp, err := c.Get("http://allowed.test/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "hello") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	resp, err = c.Get("http://denied.test/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "allowlist") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestConnect(t *testing.T) {
	ps, _ := fixture(t)
	for host, want := range map[string]string{"allowed.test:443": "200", "denied.test:443": "403"} {
		conn, err := net.Dial("tcp", ps.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, "CONNECT "+host+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
		br := bufio.NewReader(conn)
		line, _ := br.ReadString('\n')
		if !strings.Contains(line, want) {
			t.Fatalf("%s: %q", host, line)
		}
		if want == "200" {
			// The tunnel reaches the upstream HTTP server.
			_, _ = br.ReadString('\n')
			_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: allowed.test\r\nConnection: close\r\n\r\n")
			rest, _ := io.ReadAll(br)
			if !strings.Contains(string(rest), "hello from allowed.test") {
				t.Fatalf("tunnel: %q", rest)
			}
		}
		_ = conn.Close()
	}
}

func TestBadRequests(t *testing.T) {
	ps, _ := fixture(t)
	resp, err := http.Get(ps.URL + "/relative")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatal(resp.StatusCode)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ListenAndServe(ctx, "127.0.0.1:0", newProxy(t, nil)); err != nil {
		t.Fatal(err)
	}
	// A listen failure is returned, not swallowed.
	if err := ListenAndServe(context.Background(), "256.0.0.1:0", newProxy(t, nil)); err == nil {
		t.Fatal("bad listen address accepted")
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestForwardErrors(t *testing.T) {
	p := newProxy(t, quiet(), "allowed.test")
	p.Resolver = testResolver{}
	p.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route") }
	for _, c := range []struct {
		method, target string
		code           int
		body           string
	}{
		// TLS must go through CONNECT; the proxy never forwards https://.
		{http.MethodGet, "https://allowed.test/", http.StatusBadRequest, "only http://"},
		{http.MethodGet, "http://allowed.test/", http.StatusBadGateway, "no route"},
		{http.MethodConnect, "allowed.test", http.StatusBadRequest, "host:port"},
		{http.MethodConnect, "allowed.test:443", http.StatusBadGateway, "no route"},
	} {
		r := httptest.NewRequest(c.method, c.target, nil)
		if c.method == http.MethodConnect {
			r.Host = c.target
		}
		w := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
		p.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Fatalf("%s %s: %d %q", c.method, c.target, w.Code, w.Body.String())
		}
	}
}

// hijackRecorder is a ResponseRecorder that claims to support hijacking
// but fails, as a closed client connection would.
type hijackRecorder struct{ *httptest.ResponseRecorder }

func (h *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("hijack failed")
}

func TestConnectHijack(t *testing.T) {
	p := newProxy(t, quiet(), "allowed.test")
	p.Resolver = testResolver{}
	upstream, other := net.Pipe()
	defer func() { _ = other.Close() }()
	p.Dial = func(context.Context, string, string) (net.Conn, error) { return upstream, nil }
	r := httptest.NewRequest(http.MethodConnect, "allowed.test:443", nil)
	r.Host = "allowed.test:443"

	// A writer that cannot be hijacked gets a 500, and nothing is dialed.
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, r)
	if rec.Code != http.StatusInternalServerError {
		t.Fatal(rec.Code)
	}
	// A failed hijack closes the upstream connection it already dialed.
	p.ServeHTTP(&hijackRecorder{ResponseRecorder: httptest.NewRecorder()}, r)
	_ = other.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := other.Write([]byte("x")); err == nil {
		t.Fatal("upstream left open after a failed hijack")
	}
}

func TestConnectForwardsPipelinedBytes(t *testing.T) {
	// Bytes the client sends right after CONNECT, before the 200 arrives,
	// are buffered by the server and must still reach the upstream.
	ps, _ := fixture(t)
	conn, err := net.Dial("tcp", ps.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "CONNECT allowed.test:443 HTTP/1.1\r\nHost: allowed.test:443\r\n\r\n"+
		"GET / HTTP/1.1\r\nHost: allowed.test\r\nConnection: close\r\n\r\n")
	rest, _ := io.ReadAll(conn)
	if !strings.Contains(string(rest), "200 Connection Established") || !strings.Contains(string(rest), "hello from allowed.test") {
		t.Fatalf("%q", rest)
	}
}

func TestForwardStripsHopHeaders(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("X-Up", "1")
	}))
	defer up.Close()
	p := newProxy(t, quiet(), "allowed.test")
	p.Resolver = testResolver{}
	p.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, up.Listener.Addr().String())
	}
	r := httptest.NewRequest(http.MethodGet, "http://allowed.test/", nil)
	r.Header.Set("Proxy-Authorization", "secret")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("X-Up") != "1" || w.Header().Get("Keep-Alive") != "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

// TestAddressGuard checks that an allow-listed name is still refused when
// it resolves to a private, loopback, link-local or reserved address
// (ADR 0057), and that the base dial only ever sees checked addresses.
func TestAddressGuard(t *testing.T) {
	var logs strings.Builder
	p := newProxy(t, slog.New(slog.NewTextHandler(&logs, nil)),
		"meta.test", "lan.test", "private:registry.lan:5000", "mixed.test", "10.0.0.5", "private:10.0.0.6", "gone.test", "bridge.test")
	p.Resolver = testResolver{
		"meta.test":    {"169.254.169.254"},
		"lan.test":     {"192.168.1.10", "fd00::10"},
		"registry.lan": {"192.168.1.20"},
		"mixed.test":   {"127.0.0.1", "93.184.216.36"},
		"bridge.test":  {"172.17.0.1"},
	}
	var dialed []string
	p.Dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, errors.New("upstream closed")
	}
	for _, c := range []struct {
		method, target string
		code           int
		body           string
	}{
		// Allow-listed names whose every address is blocked: a denial that names the fix.
		{http.MethodConnect, "meta.test:443", http.StatusForbidden, "private:meta.test"},
		{http.MethodGet, "http://meta.test/latest/meta-data/", http.StatusForbidden, "private:meta.test"},
		{http.MethodConnect, "lan.test:443", http.StatusForbidden, "private, loopback, link-local or reserved"},
		{http.MethodConnect, "10.0.0.5:443", http.StatusForbidden, "private:10.0.0.5"},
		// The Docker bridge gateway is the host itself.
		{http.MethodConnect, "bridge.test:443", http.StatusForbidden, "private:bridge.test"},
		// A resolution failure is not a denial.
		{http.MethodConnect, "gone.test:443", http.StatusBadGateway, "no such host"},
	} {
		r := httptest.NewRequest(c.method, c.target, nil)
		if c.method == http.MethodConnect {
			r.Host = c.target
		}
		w := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
		p.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Fatalf("%s %s: %d %q", c.method, c.target, w.Code, w.Body.String())
		}
	}
	if len(dialed) != 0 {
		t.Fatalf("a blocked address was dialed: %v", dialed)
	}
	if !strings.Contains(logs.String(), `msg="egress denied" host=meta.test reason="private address"`) {
		t.Fatalf("the denial is logged with its reason: %s", logs.String())
	}

	// private: entries reach their private address, and only the checked
	// address is dialed; a mixed answer dials only its public address.
	for target, want := range map[string]string{
		"registry.lan:5000": "192.168.1.20:5000",
		"10.0.0.6:443":      "10.0.0.6:443",
		"mixed.test:443":    "93.184.216.36:443",
	} {
		dialed = nil
		r := httptest.NewRequest(http.MethodConnect, target, nil)
		r.Host = target
		w := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
		p.ServeHTTP(w, r)
		if len(dialed) != 1 || dialed[0] != want || w.Code != http.StatusBadGateway {
			t.Fatalf("%s: dialed %v, %d %q", target, dialed, w.Code, w.Body.String())
		}
	}
}

// TestRoute checks a computer's preview route (ADR 0053, settled question
// 2): the preview's address, plain HTTP or CONNECT, is dialed to the one
// service the route names, at its private address; nothing else of the
// preview network is, and the route needs no allowlist entry.
func TestRoute(t *testing.T) {
	p, err := NewComputer(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"app.localhost:8780", "app.localhost=svc:3000", "app.localhost:8780=svc", "app.localhost:0=svc:3000",
		"app.localhost:8780=svc:65536", "App_X:8780=svc:3000", "app.localhost:8780=svc:03000", "app.localhost:8780=*.svc:3000"} {
		if err := p.SetRoute(bad); err == nil {
			t.Errorf("route %q was accepted", bad)
		}
	}
	if err := p.SetRoute(" App.Localhost:8780 = icaro-app-1a2b3c4d-web:3000 "); err != nil {
		t.Fatal(err)
	}
	p.Resolver = testResolver{"icaro-app-1a2b3c4d-web": {"172.20.0.5"}, "icaro-other-9f9f9f9f-web": {"172.20.0.6"}}
	dialed := recordDials(p)
	for _, c := range []struct {
		method, target string
		code           int
		body           string
	}{
		{http.MethodGet, "http://app.localhost:8780/login", http.StatusBadGateway, "upstream closed"},
		{http.MethodGet, "http://APP.localhost.:8780/", http.StatusBadGateway, "upstream closed"},
		{http.MethodConnect, "app.localhost:8780", http.StatusBadGateway, "upstream closed"},
		// Only the routed address: another port, another preview's name
		// or the service's own name are refused like any unlisted host.
		{http.MethodGet, "http://app.localhost:3000/", http.StatusForbidden, "not in this profile's egress allowlist"},
		{http.MethodGet, "http://other.localhost:8780/", http.StatusForbidden, "not in this profile's egress allowlist"},
		{http.MethodConnect, "icaro-other-9f9f9f9f-web:3000", http.StatusForbidden, "not in this profile's egress allowlist"},
		{http.MethodGet, "http://icaro-app-1a2b3c4d-web:3000/", http.StatusForbidden, "not in this profile's egress allowlist"},
	} {
		if w := serve(p, c.method, c.target); w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s %s: %d %q", c.method, c.target, w.Code, w.Body.String())
		}
	}
	if want := []string{"172.20.0.5:3000", "172.20.0.5:3000", "172.20.0.5:3000"}; strings.Join(*dialed, " ") != strings.Join(want, " ") {
		t.Fatalf("dialed %v, want %v", *dialed, want)
	}
}
