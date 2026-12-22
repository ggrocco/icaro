package oidctest

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"icaro/internal/oidc"
)

func TestIdP(t *testing.T) {
	ctx := context.Background()
	for _, alg := range []string{oidc.AlgRS256, oidc.AlgES256} {
		idp := New(t)
		idp.Alg = alg
		idp.Next.Extra = map[string]any{"name": "Ana"}
		p := idp.Provider("http://localhost/cb?x=1")
		m, err := p.Discover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		back, err := idp.Authorize(p.AuthURL(m, "s", "n", "v"))
		if err != nil || back.Query().Get("x") != "1" {
			t.Fatal(back, err)
		}
		raw, err := p.Exchange(ctx, m, back.Query().Get("code"), "v")
		if err != nil {
			t.Fatal(err)
		}
		keys, err := p.Keys(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		c, err := p.VerifyIDToken(raw, keys, "n", time.Now())
		if err != nil || c.Name != "Ana" {
			t.Fatal(c, err)
		}
	}
}

func TestIdPRefusals(t *testing.T) {
	ctx := context.Background()
	idp := New(t)
	p := idp.Provider("http://localhost/cb")
	m, _ := p.Discover(ctx)
	// Bad authorization requests, among them a redirect URI nobody
	// registered (an open redirect at a real provider) and a registered
	// one that is not a URL.
	idp.Provider("://bad")
	for _, q := range []string{"client_id=other", "client_id=icaro-client&code_challenge_method=plain&response_type=code",
		"client_id=icaro-client&code_challenge_method=S256&response_type=code&redirect_uri=https%3A%2F%2Fevil.example%2Fcb",
		"client_id=icaro-client&code_challenge_method=S256&response_type=code&redirect_uri=%3A%2F%2Fbad"} {
		res, err := http.Get(idp.URL + "/authorize?" + q) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, res.StatusCode)
		}
	}
	// A public client must name itself; a malformed form is refused.
	idp.ClientSecret = ""
	pub := idp.Provider("http://localhost/cb")
	pub.ClientID = "other"
	if _, err := pub.Exchange(ctx, m, "x", "v"); err == nil || !strings.Contains(err.Error(), "invalid_client") {
		t.Fatal(err)
	}
	res, err := http.Post(idp.URL+"/token", "application/x-www-form-urlencoded", strings.NewReader("%zz")) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatal(res.StatusCode)
	}
	// A code used with another redirect URI is refused.
	idp.ClientSecret = "s3cret"
	if _, err := p.Exchange(ctx, m, "unknown", "v"); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatal(err)
	}
	back, _ := idp.Authorize(p.AuthURL(m, "s", "n", "v"))
	other := idp.Provider("http://localhost/other")
	if _, err := other.Exchange(ctx, m, back.Query().Get("code"), "v"); err == nil {
		t.Fatal("redirect mismatch")
	}
	if _, err := idp.Authorize("http://127.0.0.1:1/"); err == nil {
		t.Fatal("unreachable")
	}
	if _, err := url.Parse(idp.URL); err != nil {
		t.Fatal(err)
	}
}
