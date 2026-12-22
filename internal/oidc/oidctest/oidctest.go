// Package oidctest is a fake OpenID provider for tests: discovery, an
// authorization endpoint that signs in at once, a token endpoint that
// checks PKCE and the client's secret, and a key set.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/oidc"
)

// User is who the next authorization signs in.
type User struct {
	Subject       string
	Email         string
	EmailVerified bool
	AMR           []string
	// Extra claims override or add to the token's.
	Extra map[string]any
}

// IdP is a running fake provider.
type IdP struct {
	URL          string
	ClientID     string
	ClientSecret string
	// Alg signs tokens: oidc.AlgRS256 (default) or oidc.AlgES256.
	Alg string
	// Next is who the authorization endpoint signs in.
	Next User

	srv  *httptest.Server
	rsa  *rsa.PrivateKey
	ec   *ecdsa.PrivateKey
	auth sync.Map // code -> grant
	// redirects are the registered redirect URIs, as a real provider
	// keeps them: Provider registers one, and authorize sends the browser
	// only to a registered URI.
	redirects sync.Map // uri -> uri
}

type grant struct {
	nonce, challenge, redirect string
	user                       User
}

var (
	rsaOnce sync.Once
	rsaKey  *rsa.PrivateKey
)

// New starts a provider on loopback; it stops with the test.
func New(t testing.TB) *IdP {
	rsaOnce.Do(func() {
		rsaKey, _ = rsa.GenerateKey(rand.Reader, 2048) // crypto/rand never fails
	})
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p := &IdP{ClientID: "icaro-client", ClientSecret: "s3cret", Alg: oidc.AlgRS256, rsa: rsaKey, ec: ec,
		Next: User{Subject: "00u1", Email: "ana@example.com", EmailVerified: true, AMR: []string{"pwd", "mfa"}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /keys", p.keys)
	p.srv = httptest.NewServer(mux)
	p.URL = p.srv.URL
	t.Cleanup(p.srv.Close)
	return p
}

// Provider is a client of this IdP, with redirect registered.
func (p *IdP) Provider(redirect string) *oidc.Provider {
	p.redirects.Store(redirect, redirect)
	return &oidc.Provider{Issuer: p.URL, ClientID: p.ClientID, ClientSecret: p.ClientSecret, RedirectURL: redirect, HTTP: p.srv.Client()}
}

func (p *IdP) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
		"jwks_uri": p.URL + "/keys", "code_challenge_methods_supported": []string{"S256"},
	})
}

// Authorize follows an authorization URL as a browser would, signing in
// p.Next, and returns the redirect back to the client.
func (p *IdP) Authorize(authURL string) (*url.URL, error) {
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(authURL) //nolint:noctx // a test helper
	if err != nil {
		return nil, err
	}
	_ = res.Body.Close()
	return res.Location()
}

func (p *IdP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != p.ClientID || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	registered, ok := p.redirects.Load(q.Get("redirect_uri"))
	if !ok {
		http.Error(w, "redirect_uri is not registered", http.StatusBadRequest)
		return
	}
	back, err := url.Parse(registered.(string))
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	code := token()
	p.auth.Store(code, grant{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: back.String(), user: p.Next})
	bq := back.Query()
	bq.Set("code", code)
	bq.Set("state", q.Get("state"))
	back.RawQuery = bq.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound) //nolint:gosec // G710: only to a URI Provider registered
}

func (p *IdP) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id, secret, ok := r.BasicAuth()
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)
	switch {
	case p.ClientSecret != "" && (!ok || id != p.ClientID || secret != p.ClientSecret):
		tokenError(w, "invalid_client")
		return
	case p.ClientSecret == "" && r.PostForm.Get("client_id") != p.ClientID:
		tokenError(w, "invalid_client")
		return
	}
	v, found := p.auth.LoadAndDelete(r.PostForm.Get("code"))
	if !found {
		tokenError(w, "invalid_grant")
		return
	}
	g := v.(grant)
	if g.redirect != r.PostForm.Get("redirect_uri") || oidc.Challenge(r.PostForm.Get("code_verifier")) != g.challenge {
		tokenError(w, "invalid_grant")
		return
	}
	writeJSON(w, map[string]any{"id_token": p.IDToken(g.user, g.nonce), "token_type": "Bearer", "access_token": token()})
}

// IDToken signs an ID token for u.
func (p *IdP) IDToken(u User, nonce string) string {
	now := time.Now()
	c := map[string]any{
		"iss": p.URL, "sub": u.Subject, "aud": p.ClientID, "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(),
		"nonce": nonce, "email": u.Email, "email_verified": u.EmailVerified, "amr": u.AMR,
	}
	for k, v := range u.Extra {
		c[k] = v
	}
	return p.Sign(c)
}

// Sign signs any claims with the IdP's current key.
func (p *IdP) Sign(claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": p.Alg, "kid": p.Alg + "-1", "typ": "JWT"})
	b, _ := json.Marshal(claims)
	in := enc(h) + "." + enc(b)
	d := sha256.Sum256([]byte(in))
	var sig []byte
	if p.Alg == oidc.AlgES256 {
		r, s, _ := ecdsa.Sign(rand.Reader, p.ec, d[:])
		sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	} else {
		sig, _ = rsa.SignPKCS1v15(rand.Reader, p.rsa, crypto.SHA256, d[:])
	}
	return in + "." + enc(sig)
}

func (p *IdP) keys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, p.KeySet())
}

// KeySet is the IdP's public keys.
func (p *IdP) KeySet() *oidc.JWKS {
	pt := p.ec.PublicKey
	x, y := pointXY(&pt)
	return &oidc.JWKS{Keys: []oidc.JWK{
		{Kty: "RSA", Kid: oidc.AlgRS256 + "-1", Use: "sig", Alg: oidc.AlgRS256, N: enc(p.rsa.N.Bytes()), E: enc(big.NewInt(int64(p.rsa.E)).Bytes())},
		{Kty: "EC", Kid: oidc.AlgES256 + "-1", Use: "sig", Crv: "P-256", X: enc(x), Y: enc(y)},
	}}
}

func pointXY(k *ecdsa.PublicKey) (x, y []byte) {
	b, _ := k.Bytes() // a generated P-256 key always encodes
	return b[1:33], b[33:]
}

func tokenError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return strings.TrimRight(enc(b), "=")
}

// Close stops the IdP, as an outage would.
func (p *IdP) Close() { p.srv.Close() }
