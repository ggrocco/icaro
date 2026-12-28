package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icaro/internal/integration"
	"icaro/internal/secrets"
)

var testKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

func pkcs1PEM(k *rsa.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

// fakeSecrets resolves name only for its bound host.
type fakeSecrets struct {
	vals map[string]string
	host string
}

func (f fakeSecrets) ResolveFor(_ context.Context, name, host string) (string, error) {
	v, ok := f.vals[name]
	if !ok {
		return "", fmt.Errorf("%w: %s", secrets.ErrNotFound, name)
	}
	if host != f.host {
		return "", fmt.Errorf("%w: %s", secrets.ErrHostNotAllowed, name)
	}
	return v, nil
}

// fakeGitHub records the requests it gets and answers as GitHub would.
type fakeGitHub struct {
	t        *testing.T
	srv      *httptest.Server
	installs map[string]int64 // repo -> installation
	lookups  atomic.Int32
	mints    atomic.Int32
	revokes  atomic.Int32
	mintBody atomic.Value // last mint request body
	mintCode int          // overrides 201 when set
	expires  time.Time
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, installs: map[string]int64{"acme/app": 42}, expires: time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) checkJWT(r *http.Request) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(&testKey.PublicKey, crypto.SHA256, sum[:], sig) == nil
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
		f.lookups.Add(1)
		if !f.checkJWT(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/installation")
		id, ok := f.installs[repo]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%d}`, id)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		f.mints.Add(1)
		if !f.checkJWT(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.mintBody.Store(string(b))
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
		known := false
		for _, v := range f.installs {
			known = known || fmt.Sprint(v) == id
		}
		if !known {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.mintCode != 0 {
			w.WriteHeader(f.mintCode)
			_, _ = io.WriteString(w, `{"message":"nope ghs_abcdefghijklmnopqrstuvwxyz0123"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_token%d_%s","expires_at":%q}`, f.mints.Load(), id, f.expires.Format(time.RFC3339)) //nolint:gosec // fake GitHub, JSON response
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		f.revokes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

type clock struct{ t atomic.Value }

func (c *clock) now() time.Time      { return c.t.Load().(time.Time) }
func (c *clock) set(t time.Time)     { c.t.Store(t) }
func (c *clock) add(d time.Duration) { c.set(c.now().Add(d)) }

func setup(t *testing.T, f *fakeGitHub, vals map[string]string) (*Provider, *clock, integration.AppTokenRequest) {
	t.Helper()
	u, _ := url.Parse(f.srv.URL)
	if vals == nil {
		vals = map[string]string{"github.app_id": " 123 ", "github.app_private_key": pkcs1PEM(testKey)}
	}
	c := &clock{}
	c.set(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	p := New(Options{Secrets: fakeSecrets{vals: vals, host: u.Hostname()}, Now: c.now})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	r := integration.AppTokenRequest{
		Integration: "github", Host: u.Hostname(), APIBase: f.srv.URL + "/",
		Repository: "acme/app", Permissions: map[string]string{"issues": "write", "metadata": "read"},
		Client: f.srv.Client(),
	}
	return p, c, r
}

func TestTokenLooksUpMintsAndCaches(t *testing.T) {
	f := newFake(t)
	p, c, r := setup(t, f, nil)
	ctx := context.Background()
	tok, err := p.Token(ctx, r)
	if err != nil || tok != "ghs_token1_42" {
		t.Fatal(tok, err)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(f.mintBody.Load().(string)), &body)
	if fmt.Sprint(body["repositories"]) != "[app]" || fmt.Sprint(body["permissions"]) != "map[issues:write metadata:read]" {
		t.Fatalf("minting asks for exactly one repository and the declared permissions: %v", body)
	}
	// Reused while it has more than five minutes left.
	c.add(54 * time.Minute)
	if tok, _ := p.Token(ctx, r); tok != "ghs_token1_42" || f.mints.Load() != 1 || f.lookups.Load() != 1 {
		t.Fatal(tok, f.mints.Load(), f.lookups.Load())
	}
	// Within five minutes of expiry it is minted again; the installation
	// lookup is still cached.
	c.add(2 * time.Minute)
	if tok, _ := p.Token(ctx, r); tok != "ghs_token2_42" || f.lookups.Load() != 1 {
		t.Fatal(tok, f.lookups.Load())
	}
	// Other permissions are another token.
	r2 := r
	r2.Permissions = map[string]string{"checks": "write"}
	if tok, _ := p.Token(ctx, r2); tok != "ghs_token3_42" {
		t.Fatal(tok)
	}
	// Forget drops it; the next call mints.
	p.Forget(ctx, r)
	if tok, _ := p.Token(ctx, r); tok != "ghs_token4_42" {
		t.Fatal(tok)
	}
	// The installation lookup expires after its TTL.
	c.add(2 * time.Hour)
	f.expires = c.now().Add(time.Hour)
	if _, err := p.Token(ctx, r); err != nil || f.lookups.Load() != 2 {
		t.Fatal(err, f.lookups.Load())
	}
}

func TestTokenUsesTriggerInstallation(t *testing.T) {
	f := newFake(t)
	p, _, r := setup(t, f, nil)
	r.Installation = 42
	if tok, err := p.Token(context.Background(), r); err != nil || tok != "ghs_token1_42" || f.lookups.Load() != 0 {
		t.Fatal(tok, err, f.lookups.Load())
	}
	// An installation GitHub does not know for the repository falls back
	// to the lookup.
	r.Installation = 7
	r.Permissions = map[string]string{"contents": "read"}
	if tok, err := p.Token(context.Background(), r); err != nil || tok != "ghs_token3_42" || f.lookups.Load() != 1 {
		t.Fatal(tok, err, f.lookups.Load())
	}
	// Then the looked-up installation's cached token serves.
	if tok, err := p.Token(context.Background(), r); err != nil || tok != "ghs_token3_42" {
		t.Fatal(tok, err)
	}
}

func TestTokenFallbackFindsCachedToken(t *testing.T) {
	f := newFake(t)
	p, _, r := setup(t, f, nil)
	if _, err := p.Token(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	r.Installation = 7
	if tok, err := p.Token(context.Background(), r); err != nil || tok != "ghs_token1_42" || f.mints.Load() != 2 {
		t.Fatal(tok, err, f.mints.Load())
	}
}

func TestTokenErrors(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	p, _, r := setup(t, f, nil)

	r404 := r
	r404.Repository = "acme/other"
	if _, err := p.Token(ctx, r404); err == nil || !strings.Contains(err.Error(), "not installed on acme/other") {
		t.Fatal(err)
	}
	r404.Installation = 7
	if _, err := p.Token(ctx, r404); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatal(err)
	}

	f.mintCode = http.StatusForbidden
	if _, err := p.Token(ctx, r); err == nil || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), "ghs_abc") {
		t.Fatalf("a refused mint names the status, with tokens redacted: %v", err)
	}
	f.mintCode = 0

	bad := []struct {
		name string
		mod  func(*integration.AppTokenRequest)
		want string
	}{
		{"no client", func(r *integration.AppTokenRequest) { r.Client = nil }, "no HTTP client"},
		{"no host", func(r *integration.AppTokenRequest) { r.Host = "" }, "no integration or host"},
		{"bad repo", func(r *integration.AppTokenRequest) { r.Repository = "acme/../x" }, "not owner/name"},
		{"dot repo", func(r *integration.AppTokenRequest) { r.Repository = "acme/.." }, "not owner/name"},
		{"other host", func(r *integration.AppTokenRequest) { r.APIBase = "https://evil.example" }, "not on"},
		{"bad base", func(r *integration.AppTokenRequest) { r.APIBase = "::" }, "not on"},
	}
	for _, c := range bad {
		rr := r
		c.mod(&rr)
		if _, err := p.Token(ctx, rr); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		if err := p.Revoke(ctx, rr, "x"); err == nil {
			t.Errorf("%s: revoke: nil error", c.name)
		}
	}
}

func TestCredentialErrors(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	cases := []struct {
		vals map[string]string
		want string
	}{
		{map[string]string{"github.app_private_key": pkcs1PEM(testKey)}, "github.app_id"},
		{map[string]string{"github.app_id": "1"}, "github.app_private_key"},
		{map[string]string{"github.app_id": "1", "github.app_private_key": "nope"}, "not a PEM private key"},
		{map[string]string{"github.app_id": "", "github.app_private_key": pkcs1PEM(testKey)}, "empty app id"},
	}
	for _, c := range cases {
		p, _, r := setup(t, f, c.vals)
		if _, err := p.Token(ctx, r); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.want, err)
		}
	}
	// Credentials bound to another host are not read.
	p, _, r := setup(t, f, nil)
	r.Host, r.APIBase = "localhost", strings.Replace(f.srv.URL, "127.0.0.1", "localhost", 1)
	if _, err := p.Token(ctx, r); !errors.Is(err, secrets.ErrHostNotAllowed) {
		t.Fatal(err)
	}
	none := New(Options{})
	if _, err := none.jwt(ctx, r); err == nil {
		t.Fatal("no secret store")
	}
}

func TestUnexpectedResponses(t *testing.T) {
	ctx := context.Background()
	answers := map[string]string{}
	codes := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.Method + " " + r.URL.Path
		if c := codes[k]; c != 0 {
			w.WriteHeader(c)
		}
		_, _ = io.WriteString(w, answers[k])
	}))
	defer srv.Close()
	f := &fakeGitHub{srv: srv}
	p, _, r := setup(t, f, nil)

	codes["GET /repos/acme/app/installation"] = http.StatusInternalServerError
	if _, err := p.Token(ctx, r); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatal(err)
	}
	codes["GET /repos/acme/app/installation"] = 0
	answers["GET /repos/acme/app/installation"] = `{"id":0}`
	if _, err := p.Token(ctx, r); err == nil || !strings.Contains(err.Error(), "unexpected response") {
		t.Fatal(err)
	}
	answers["GET /repos/acme/app/installation"] = `{"id":5}`
	codes["POST /app/installations/5/access_tokens"] = http.StatusCreated
	answers["POST /app/installations/5/access_tokens"] = `{}`
	if _, err := p.Token(ctx, r); err == nil || !strings.Contains(err.Error(), "unexpected response") {
		t.Fatal(err)
	}
	// No expiry: an hour is assumed.
	answers["POST /app/installations/5/access_tokens"] = `{"token":"ghs_x"}`
	if tok, err := p.Token(ctx, r); err != nil || tok != "ghs_x" {
		t.Fatal(tok, err)
	}
	codes["DELETE /installation/token"] = http.StatusForbidden
	if err := p.Revoke(ctx, r, "ghs_x"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatal(err)
	}
	srv.Close()
	if err := p.Revoke(ctx, r, "ghs_x"); err == nil {
		t.Fatal("a dead server fails the revoke")
	}
	p.Forget(ctx, r)
	if _, err := p.Token(ctx, r); err == nil {
		t.Fatal("a dead server fails the lookup")
	}
}

func TestRevoke(t *testing.T) {
	f := newFake(t)
	p, _, r := setup(t, f, nil)
	ctx := context.Background()
	tok, _ := p.Token(ctx, r)
	if err := p.Revoke(ctx, r, tok); err != nil || f.revokes.Load() != 1 {
		t.Fatal(err)
	}
	if again, _ := p.Token(ctx, r); again == tok {
		t.Fatal("a revoked token left the cache")
	}
}

func TestRunPrunesAndStops(t *testing.T) {
	c := &clock{}
	c.set(time.Unix(0, 0))
	p := New(Options{Now: c.now, Prune: time.Millisecond})
	if p.Name() != "github-app" {
		t.Fatal(p.Name())
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- p.Run(ctx) }()
	_ = p.do(ctx, func(s *state) {
		s.tokens["a"] = cachedToken{token: "t", expires: time.Unix(10, 0)}
		s.tokens["b"] = cachedToken{token: "t", expires: time.Unix(1000, 0)}
		s.installs["a"] = cachedInstall{id: 1, expires: time.Unix(10, 0)}
		s.installs["b"] = cachedInstall{id: 1, expires: time.Unix(1000, 0)}
	})
	c.set(time.Unix(100, 0))
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		_ = p.do(ctx, func(s *state) { n = len(s.tokens) + len(s.installs) })
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not pruned")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// With the loop gone, calls end with their context.
	cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer ccancel()
	if err := p.do(cctx, func(*state) {}); err == nil {
		t.Fatal("no loop, no answer")
	}
}

func TestDoWaitsForItsContext(t *testing.T) {
	p := New(Options{})
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error)
	go func() {
		got <- p.do(ctx, func(*state) {})
	}()
	f := <-p.reqs // taken, but not run yet
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f(&state{})
}

func TestParsePrivateKey(t *testing.T) {
	if _, err := ParsePrivateKey(pkcs1PEM(testKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePrivateKey("not pem"); err == nil {
		t.Fatal("not pem")
	}
}

func TestSignJWT(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	tok, err := SignJWT("123", testKey, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cl, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	_ = json.Unmarshal(cl, &claims)
	if string(hdr) != `{"alg":"RS256","typ":"JWT"}` || claims["iss"] != "123" || claims["iat"] != float64(999_940) || claims["exp"] != float64(1_000_540) {
		t.Fatalf("%s %v", hdr, claims)
	}
	f := &fakeGitHub{}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if !f.checkJWT(r) {
		t.Fatal("signature does not verify")
	}
	broken := &rsa.PrivateKey{PublicKey: testKey.PublicKey} // no private part
	if _, err := SignJWT("1", broken, now); err == nil {
		t.Fatal("broken key signs")
	}
}

func TestSnippetCutsLongBodies(t *testing.T) {
	if s := snippet([]byte(strings.Repeat("a", 400))); len(s) != 303 {
		t.Fatal(len(s))
	}
}

func TestMintSkipsTheCache(t *testing.T) {
	f := newFake(t)
	p, _, r := setup(t, f, nil)
	ctx := context.Background()
	a, exp, err := p.Mint(ctx, r)
	if err != nil || !exp.Equal(f.expires) {
		t.Fatal(a, exp, err)
	}
	b, _, err := p.Mint(ctx, r)
	if err != nil || a == b || f.mints.Load() != 2 {
		t.Fatal("every Mint is a fresh token:", a, b, err)
	}
	if tok, _ := p.Token(ctx, r); tok == a || tok == b {
		t.Fatal("a step's token never reaches the actions' cache")
	}
	// A stale trigger installation falls back to the lookup.
	r.Installation = 999
	if _, _, err := p.Mint(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Repository = "acme/missing"
	if _, _, err := p.Mint(ctx, r); err == nil {
		t.Fatal("not installed")
	}
	r.Installation = 0
	if _, _, err := p.Mint(ctx, r); err == nil {
		t.Fatal("not installed")
	}
	r.Client = nil
	if _, _, err := p.Mint(ctx, r); err == nil {
		t.Fatal("bad request")
	}
	f.mintCode = http.StatusForbidden
	r.Client, r.Repository = f.srv.Client(), "acme/app"
	if _, _, err := p.Mint(ctx, r); err == nil {
		t.Fatal("refused mint")
	}
}

func TestReadTokenLeavesNoLastError(t *testing.T) {
	f := newFake(t)
	p, _, r := setup(t, f, nil)
	ctx := context.Background()
	if tok, err := p.ReadToken(ctx, r); err != nil || tok == "" {
		t.Fatal(tok, err)
	}
	r.Repository = "acme/missing"
	if _, err := p.ReadToken(ctx, r); err == nil {
		t.Fatal("not installed")
	}
	if _, ok := p.LastError(ctx, r.Host); ok {
		t.Fatal("a repository cache miss is not the App's last error")
	}
}
