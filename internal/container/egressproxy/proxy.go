// Package egressproxy is the forward proxy that enforces a profile's
// mandatory egress allowlist (ADR 0005). It runs inside a helper container
// that sits on both the profile's internal network and the outside
// network; agent containers can only reach the outside through it.
//
// It speaks HTTP CONNECT (for TLS) and absolute-URI HTTP forwarding, and
// denies every host and port that is not allow-listed. It never inspects
// TLS.
//
// An allow-listed host is also checked by address (ADR 0057): the proxy
// resolves it, refuses addresses in private, loopback, link-local and
// reserved ranges (internal/netguard), and connects to the address it
// checked. A host listed as "private:host" may resolve to such addresses.
//
// An entry also limits the port (ADR 0058): without one it allows 443 for
// CONNECT and 80 for plain HTTP; "host:port" allows that port instead.
//
// A coding session's computer proxy also holds one route (ADR 0053,
// settled question 6): the address of the session's own preview, as people
// open it, mapped to the preview's service, which the proxy dials instead.
package egressproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"icaro/internal/netguard"
)

// PrivatePrefix marks an allowlist entry whose host may resolve to a
// private, loopback, link-local or reserved address, such as a registry on
// the LAN: "private:registry.lan:5000" or "private:*.corp.example".
const PrivatePrefix = netguard.PrivatePrefix

// The ports an allowlist entry without one allows (ADR 0058).
const (
	ConnectPort = "443" // CONNECT, i.e. TLS
	HTTPPort    = "80"  // absolute-URI plain HTTP
)

// errNotAllowed is the upstream dial's own allowlist refusal.
var errNotAllowed = errors.New("icaro egress: not in this profile's egress allowlist")

// Proxy is the HTTP handler.
type Proxy struct {
	Allow netguard.Allowlist
	Log   *slog.Logger
	// Resolver resolves upstream host names (tests inject one).
	Resolver netguard.Resolver
	// Dial connects to an upstream address the address guard has already
	// checked (tests inject one). Every upstream connection goes through
	// the guard first; nothing dials a host name directly.
	Dial netguard.DialFunc
	// Routes map an address a computer's browser opens, "host:port", to
	// the one service the proxy dials for it instead (SetRoute). A routed
	// address needs no allowlist entry, and its service may be private.
	Routes map[string]string
	// Relay is the injection relay (ServeWithInjection sets it); nil
	// without one. Plain-HTTP requests for GHLocalAPIHost go to it.
	Relay http.Handler

	transport *http.Transport
}

// hostRe is a DNS name a route may use: lower-case labels of letters,
// digits and inner hyphens.
var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// routeAddr checks one side of a route, a DNS name and a port, and returns
// it in canonical form.
func routeAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return "", fmt.Errorf("%q is not host:port", addr)
	}
	host = strings.ToLower(host)
	n, err := strconv.Atoi(port)
	if !hostRe.MatchString(host) || len(host) > 253 || err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", fmt.Errorf("%q is not a DNS name and a port", addr)
	}
	return net.JoinHostPort(host, port), nil
}

// SetRoute adds a route, "host:port=service:port": requests for host on
// port, plain HTTP or CONNECT, are dialed to service on its port, which
// may resolve to a private address. A computer's proxy holds one, to its
// session's own preview (ADR 0053, settled question 2).
func (p *Proxy) SetRoute(route string) error {
	from, to, ok := strings.Cut(route, "=")
	if !ok {
		return fmt.Errorf("route %q is not host:port=service:port", route)
	}
	from, err := routeAddr(from)
	if err != nil {
		return fmt.Errorf("route %q: %w", route, err)
	}
	if to, err = routeAddr(to); err != nil {
		return fmt.Errorf("route %q: %w", route, err)
	}
	if p.Routes == nil {
		p.Routes = map[string]string{}
	}
	p.Routes[from] = to
	return nil
}

// routed returns the service a route sends host and port to.
func (p *Proxy) routed(host, port string) (string, bool) {
	to, ok := p.Routes[net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), port)]
	return to, ok
}

// New returns a proxy for the allowlist entries allow,
// [private:]host[:port] (netguard.ParseRule); an invalid entry is an
// error.
func New(allow []string, log *slog.Logger) (*Proxy, error) {
	rules, err := netguard.ParseAllowlist(allow)
	if err != nil {
		return nil, err
	}
	return build(rules, log), nil
}

// NewComputer returns the proxy of a computer (ADR 0053): its allowlist
// may also hold "*", any public host, which the address guard still
// checks (netguard.ParseComputerAllowlist).
func NewComputer(allow []string, log *slog.Logger) (*Proxy, error) {
	rules, err := netguard.ParseComputerAllowlist(allow)
	if err != nil {
		return nil, err
	}
	return build(rules, log), nil
}

func build(rules netguard.Allowlist, log *slog.Logger) *Proxy {
	if log == nil {
		log = slog.Default()
	}
	p := &Proxy{Allow: rules, Log: log, Resolver: net.DefaultResolver}
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	p.Dial = d.DialContext
	p.transport = &http.Transport{
		Proxy: nil, // never chain through the environment
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return p.dialUpstream(ctx, network, addr, HTTPPort)
		},
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second,
	}
	return p
}

// dialUpstream connects to addr if the allowlist allows it, defaultPort
// being what an entry without a port allows. The address guard resolves
// the host and connects only to an address outside the blocked ranges,
// unless the matching entry is private:. It applies the allowlist itself,
// so the HTTP transport cannot dial anything ServeHTTP refused.
func (p *Proxy) dialUpstream(ctx context.Context, network, addr, defaultPort string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if to, ok := p.routed(host, port); ok {
		// The preview's service is on the preview network, a private
		// address; the route names it and nothing else.
		return netguard.Dial(p.Resolver, p.Dial, func(string) bool { return true })(ctx, network, to)
	}
	rule, ok := p.Allow.Match(host, port, defaultPort)
	if !ok {
		return nil, errNotAllowed
	}
	private := func(string) bool { return rule.Private }
	return netguard.Dial(p.Resolver, p.Dial, private)(ctx, network, addr)
}

// permit checks host and port against the allowlist, defaultPort being
// what an entry without a port allows, and answers the refusal when they
// are not allowed: a listed host on an unlisted port gets the entry that
// would allow it.
func (p *Proxy) permit(w http.ResponseWriter, host, port, defaultPort string) (netguard.Rule, bool) {
	if _, ok := p.routed(host, port); ok {
		return netguard.Rule{Host: host, Port: port, Private: true}, true
	}
	if rule, ok := p.Allow.Match(host, port, defaultPort); ok {
		return rule, true
	}
	listed, ok := p.Allow.Named(host)
	if !ok {
		p.Log.Warn("egress denied", "host", host, "port", port, "reason", "not allow-listed")
		http.Error(w, "icaro egress: "+host+" is not in this profile's egress allowlist", http.StatusForbidden)
		return netguard.Rule{}, false
	}
	p.Log.Warn("egress denied", "host", host, "port", port, "reason", "port not listed")
	http.Error(w, "icaro egress: port "+port+" of "+host+" is not in this profile's egress allowlist; an entry without a port "+
		"allows only 443 for CONNECT and 80 for plain HTTP, so list "+entry(host, port, listed.Private)+" to allow it", http.StatusForbidden)
	return netguard.Rule{}, false
}

// entry is the narrowest allowlist entry for host on port ("" for the
// default port), with the private: prefix when private.
func entry(host, port string, private bool) string {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if a, err := netip.ParseAddr(h); err == nil {
		h = a.Unmap().String()
	}
	return netguard.Rule{Host: h, Port: port, Private: private}.String()
}

// upstreamError answers a failed upstream connection: a host refused by
// the address guard is a denial (403) that says how to allow it; any
// other failure is a bad gateway.
func (p *Proxy) upstreamError(w http.ResponseWriter, host string, rule netguard.Rule, err error) {
	if errors.Is(err, netguard.ErrBlocked) {
		p.Log.Warn("egress denied", "host", host, "reason", "private address")
		http.Error(w, "icaro egress: "+host+" resolves only to private, loopback, link-local or reserved addresses; "+
			"to allow it, list it as "+entry(host, rule.Port, true)+" in this profile's egress allowlist", http.StatusForbidden)
		return
	}
	http.Error(w, "icaro egress proxy: "+err.Error(), http.StatusBadGateway)
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" {
		http.Error(w, "icaro egress proxy: absolute URL required", http.StatusBadRequest)
		return
	}
	if r.URL.Scheme != "http" {
		http.Error(w, "icaro egress proxy: only http:// may be forwarded; use CONNECT for TLS", http.StatusBadRequest)
		return
	}
	host, port := r.URL.Hostname(), r.URL.Port()
	if port == "" {
		port = HTTPPort
	}
	if strings.EqualFold(host, GHLocalAPIHost) {
		p.ghLocal(w, r, port)
		return
	}
	rule, ok := p.permit(w, host, port, HTTPPort)
	if !ok {
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	removeHopHeaders(out.Header)
	resp, err := p.transport.RoundTrip(out)
	if err != nil {
		p.upstreamError(w, host, rule, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	removeHopHeaders(resp.Header)
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// ghLocal hands a gh request for its development host to the relay as
// /github/api/<path>, which checks the step's token and narrows it like
// any other (ADR 0041). Without a relay the host does not exist.
func (p *Proxy) ghLocal(w http.ResponseWriter, r *http.Request, port string) {
	if p.Relay == nil || port != HTTPPort {
		http.Error(w, "icaro egress proxy: "+GHLocalAPIHost+" is served only to steps with GitHub access", http.StatusForbidden)
		return
	}
	out := r.Clone(r.Context())
	out.URL = &url.URL{Path: "/github/api" + r.URL.Path, RawQuery: r.URL.RawQuery}
	if r.URL.RawPath != "" {
		out.URL.RawPath = "/github/api" + r.URL.RawPath
	}
	out.RequestURI = out.URL.RequestURI()
	out.Host = "icaro-inject"
	removeHopHeaders(out.Header)
	p.Relay.ServeHTTP(w, out)
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "icaro egress proxy: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	rule, ok := p.permit(w, host, port, ConnectPort)
	if !ok {
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	upstream, err := p.dialUpstream(r.Context(), "tcp", net.JoinHostPort(host, port), ConnectPort)
	if err != nil {
		p.upstreamError(w, host, rule, err)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	if n := buf.Reader.Buffered(); n > 0 {
		pending := make([]byte, n)
		_, _ = buf.Read(pending)
		_, _ = upstream.Write(pending)
	}
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(upstream, client)
	go pipe(client, upstream)
	<-done
	<-done
	_ = client.Close()
	_ = upstream.Close()
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func removeHopHeaders(h http.Header) {
	for _, k := range hopHeaders {
		h.Del(k)
	}
}

// ListenAndServe runs the proxy on addr until ctx ends.
func ListenAndServe(ctx context.Context, addr string, p *Proxy) error {
	p.Log.Info("egress proxy listening", "addr", addr, "allow", p.Allow.String())
	return Serve(ctx, addr, p)
}

// Serve runs h on addr until ctx ends.
func Serve(ctx context.Context, addr string, h http.Handler) error {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 15 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	case err := <-errCh:
		return err
	}
}
