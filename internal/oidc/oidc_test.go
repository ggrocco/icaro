package oidc_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"icaro/internal/oidc"
	"icaro/internal/oidc/oidctest"
)

const redirect = "http://localhost:8787/api/v1/auth/oidc/okta/callback"

// signIn runs the whole flow against the fake IdP.
func signIn(t *testing.T, idp *oidctest.IdP, p *oidc.Provider) (*oidc.Claims, error) {
	t.Helper()
	ctx := context.Background()
	m, err := p.Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	back, err := idp.Authorize(p.AuthURL(m, "st", "nonce-1", "verifier-verifier-verifier-verifier-verifier"))
	if err != nil {
		t.Fatal(err)
	}
	if back.Query().Get("state") != "st" || !strings.HasPrefix(back.String(), redirect) {
		t.Fatalf("redirect %s", back)
	}
	raw, err := p.Exchange(ctx, m, back.Query().Get("code"), "verifier-verifier-verifier-verifier-verifier")
	if err != nil {
		return nil, err
	}
	keys, err := p.Keys(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	return p.VerifyIDToken(raw, keys, "nonce-1", time.Now())
}

func TestSignInFlow(t *testing.T) {
	for _, alg := range []string{oidc.AlgRS256, oidc.AlgES256} {
		t.Run(alg, func(t *testing.T) {
			idp := oidctest.New(t)
			idp.Alg = alg
			c, err := signIn(t, idp, idp.Provider(redirect))
			if err != nil {
				t.Fatal(err)
			}
			if c.Subject != "00u1" || c.Email != "ana@example.com" || !bool(c.EmailVerified) || !c.MFA(oidc.MFAMethods) {
				t.Fatalf("%+v", c)
			}
		})
	}
}

func TestPublicClient(t *testing.T) {
	idp := oidctest.New(t)
	idp.ClientSecret = ""
	if _, err := signIn(t, idp, idp.Provider(redirect)); err != nil {
		t.Fatal(err)
	}
}

func TestExchangeRefusals(t *testing.T) {
	idp := oidctest.New(t)
	ctx := context.Background()
	p := idp.Provider(redirect)
	m, err := p.Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A wrong secret, a wrong verifier and an unknown code are refused.
	bad := *p
	bad.ClientSecret = "nope"
	back, _ := idp.Authorize(p.AuthURL(m, "s", "n", "v1"))
	if _, err := bad.Exchange(ctx, m, back.Query().Get("code"), "v1"); !errors.Is(err, oidc.ErrInvalid) {
		t.Fatal(err)
	}
	back, _ = idp.Authorize(p.AuthURL(m, "s", "n", "v1"))
	if _, err := p.Exchange(ctx, m, back.Query().Get("code"), "v2"); !errors.Is(err, oidc.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := p.Exchange(ctx, m, "unknown", "v1"); !errors.Is(err, oidc.ErrInvalid) {
		t.Fatal(err)
	}
	// A token endpoint that answers without an ID token, or not at all.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"access_token":"x"}`)) }))
	defer srv.Close()
	if _, err := p.Exchange(ctx, &oidc.Metadata{TokenEndpoint: srv.URL}, "c", "v"); err == nil || !strings.Contains(err.Error(), "no id_token") {
		t.Fatal(err)
	}
	if _, err := p.Exchange(ctx, &oidc.Metadata{TokenEndpoint: "http://127.0.0.1:1/token"}, "c", "v"); err == nil { //nolint:gosec // G101: a test URL, no credential
		t.Fatal("unreachable token endpoint")
	}
	if _, err := p.Exchange(ctx, &oidc.Metadata{TokenEndpoint: "://bad"}, "c", "v"); err == nil {
		t.Fatal("bad URL")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("{"))
	}))
	defer slow.Close()
	if _, err := p.Exchange(ctx, &oidc.Metadata{TokenEndpoint: slow.URL}, "c", "v"); err == nil {
		t.Fatal("truncated body")
	}
}

func TestDiscoverRefusals(t *testing.T) {
	ctx := context.Background()
	doc := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := doc[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	p := &oidc.Provider{Issuer: srv.URL, ClientID: "c"}
	set := func(s string) { doc["/.well-known/openid-configuration"] = strings.ReplaceAll(s, "ISS", srv.URL) }
	for _, c := range []struct{ doc, want string }{
		{"", "404"},
		{"{", "invalid"},
		{`{"issuer":"https://other"}`, "names issuer"},
		{`{"issuer":"ISS","authorization_endpoint":"http://evil.example/a","token_endpoint":"ISS/t","jwks_uri":"ISS/k"}`, "must be https"},
		{`{"issuer":"ISS","authorization_endpoint":"ISS/a","token_endpoint":"ISS/t","jwks_uri":"ISS/k","code_challenge_methods_supported":["plain"]}`, "PKCE"},
	} {
		if c.doc == "" {
			delete(doc, "/.well-known/openid-configuration")
		} else {
			set(c.doc)
		}
		if _, err := p.Discover(ctx); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.doc, err)
		}
	}
	set(`{"issuer":"ISS","authorization_endpoint":"ISS/a?x=1","token_endpoint":"ISS/t","jwks_uri":"ISS/k"}`)
	m, err := p.Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(p.AuthURL(m, "s", "n", "v"))
	if u.Query().Get("x") != "1" || u.Query().Get("scope") != "openid email profile" || u.Query().Get("code_challenge") != oidc.Challenge("v") {
		t.Fatal(u)
	}
	p.Scopes = []string{"openid", "groups"}
	u, _ = url.Parse(p.AuthURL(m, "s", "n", "v"))
	if u.Query().Get("scope") != "openid groups" {
		t.Fatal(u)
	}
	if _, err := p.Keys(ctx, m); err == nil {
		t.Fatal("missing key set")
	}
	unreachable := &oidc.Provider{Issuer: "http://127.0.0.1:1"}
	if _, err := unreachable.Discover(ctx); err == nil {
		t.Fatal("unreachable")
	}
	if _, err := (&oidc.Provider{Issuer: "http://bad host"}).Discover(ctx); err == nil {
		t.Fatal("bad URL")
	}
}

func TestCheckURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"https://acme.okta.com":                true,
		"https://acme.okta.com/oauth2/default": true,
		"http://localhost:9000":                true,
		"http://127.0.0.1:9000":                true,
		"http://[::1]:9000":                    true,
		"http://acme.okta.com":                 false,
		"ftp://acme.okta.com":                  false,
		"/relative":                            false,
		"https://user@acme.okta.com":           false,
		"https://acme.okta.com/#x":             false,
		"::":                                   false,
	} {
		if err := oidc.CheckURL(u); (err == nil) != ok {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestVerifyIDToken(t *testing.T) {
	idp := oidctest.New(t)
	p := idp.Provider(redirect)
	keys := idp.KeySet()
	now := time.Now()
	base := func() map[string]any {
		return map[string]any{"iss": idp.URL, "sub": "00u1", "aud": idp.ClientID, "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(), "nonce": "n"}
	}
	with := func(k string, v any) map[string]any {
		c := base()
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
		return c
	}
	if c, err := p.VerifyIDToken(idp.Sign(base()), keys, "n", now); err != nil || c.MFA(oidc.MFAMethods) || bool(c.EmailVerified) {
		t.Fatal(c, err)
	}
	for name, claims := range map[string]map[string]any{
		"issuer":       with("iss", "https://other"),
		"audience":     with("aud", "other"),
		"multi aud":    with("aud", []string{idp.ClientID, "other"}),
		"azp":          with("azp", "other"),
		"no subject":   with("sub", ""),
		"long subject": with("sub", strings.Repeat("s", 256)),
		"expired":      with("exp", now.Add(-2*time.Minute).Unix()),
		"no exp":       with("exp", nil),
		"future iat":   with("iat", now.Add(2*time.Minute).Unix()),
		"no iat":       with("iat", nil),
		"nbf":          with("nbf", now.Add(2*time.Minute).Unix()),
		"nonce":        with("nonce", "other"),
		"bad aud type": with("aud", 5),
		"bad sub type": with("sub", 5),
	} {
		if _, err := p.VerifyIDToken(idp.Sign(claims), keys, "n", now); !errors.Is(err, oidc.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An empty expected nonce never matches.
	if _, err := p.VerifyIDToken(idp.Sign(with("nonce", "")), keys, "", now); !errors.Is(err, oidc.ErrInvalid) {
		t.Fatal(err)
	}
	// Multiple audiences with azp naming this client, string booleans.
	c := with("aud", []string{idp.ClientID, "other"})
	c["azp"] = idp.ClientID
	c["email_verified"] = "true"
	c["amr"] = []string{"pwd", "hwk"}
	got, err := p.VerifyIDToken(idp.Sign(c), keys, "n", now)
	if err != nil || !bool(got.EmailVerified) || !got.MFA(oidc.MFAMethods) || got.MFA([]string{"otp"}) {
		t.Fatal(got, err)
	}
	// A token signed by another key, or not a token.
	other := oidctest.New(t)
	other.Alg = oidc.AlgES256
	if _, err := p.VerifyIDToken(other.Sign(base()), keys, "n", now); !errors.Is(err, oidc.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := p.VerifyIDToken("x.y", keys, "n", now); !errors.Is(err, oidc.ErrInvalid) {
		t.Fatal(err)
	}
}
