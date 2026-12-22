package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"icaro/internal/config"
)

func TestAccountsWiring(t *testing.T) {
	host := startFakeDocker(t, &fakeDocker{})
	mode := func(a *App) string {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/mode", nil))
		return rec.Body.String()
	}
	if m := mode(newTestApp(t, host, nil)); !strings.Contains(m, `"token"`) {
		t.Fatalf("default mode: %s", m)
	}
	a := newTestApp(t, host, func(c *config.Config) {
		c.Auth.Mode, c.Auth.RPID = config.AuthAccounts, "localhost"
		c.Daemon.UITrustLoopback = true
	})
	if m := mode(a); !strings.Contains(m, `"accounts"`) {
		t.Fatalf("accounts mode: %s", m)
	}
}

func TestOIDCWiring(t *testing.T) {
	host := startFakeDocker(t, &fakeDocker{})
	a := newTestApp(t, host, func(c *config.Config) {
		c.Auth.Mode, c.Auth.RPID = config.AuthAccounts, "localhost"
		c.Auth.OIDC = []config.OIDCProvider{
			{Name: "okta", Label: "Okta", Issuer: "https://acme.okta.com", ClientID: "c", ClientSecret: "okta-secret"},
			{Name: "local", Issuer: "http://127.0.0.1:1", ClientID: "c"},
		}
	})
	ps := providers(a, "https://icaro.example.com")
	if len(ps) != 2 || ps[0].Client.RedirectURL != "https://icaro.example.com/api/v1/auth/oidc/okta/callback" || ps[1].Secret != nil {
		t.Fatalf("%+v", ps)
	}
	ctx := context.Background()
	if _, err := ps[0].Secret(ctx); err == nil {
		t.Fatal("a missing secret resolved")
	}
	if err := a.Secrets.Set(ctx, "okta-secret", "s3cret", []string{"acme.okta.com"}); err != nil {
		t.Fatal(err)
	}
	if s, err := ps[0].Secret(ctx); err != nil || s != "s3cret" {
		t.Fatal(s, err)
	}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/mode", nil))
	if !strings.Contains(rec.Body.String(), `"label": "Okta"`) {
		t.Fatal(rec.Body.String())
	}
}
