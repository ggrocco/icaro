package app

import (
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
