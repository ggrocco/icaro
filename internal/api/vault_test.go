package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/crypto"
	"icaro/internal/service"
	"icaro/internal/store"
	"icaro/internal/vault"
)

type vaultFixture struct {
	t                  *testing.T
	srv                *httptest.Server
	st                 *store.Store
	v                  *vault.Service
	admin, write, read string
}

func newVaultFixture(t *testing.T) *vaultFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(service.New(service.Options{Store: st, Key: key, LogsDir: t.TempDir(), Log: quiet}), quiet)
	f := &vaultFixture{t: t, st: st, v: vault.New(st, key)}
	RegisterVault(s, f.v)
	f.srv = httptest.NewServer(s.Handler())
	t.Cleanup(f.srv.Close)
	for _, tok := range []struct {
		name, scope string
		dst         *string
	}{{"ops", store.ScopeAdmin, &f.admin}, {"writer", store.ScopeWrite, &f.write}, {"reader", store.ScopeRead, &f.read}} {
		plain, hash, _ := crypto.NewToken()
		if _, err := st.CreateToken(ctx, tok.name, hash, tok.scope); err != nil {
			t.Fatal(err)
		}
		*tok.dst = plain
	}
	return f
}

func (f *vaultFixture) do(method, path, tok, body string) (int, string) {
	f.t.Helper()
	req, _ := http.NewRequest(method, f.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestVaultRoutes(t *testing.T) {
	f := newVaultFixture(t)
	const secret = "hunter2-very-secret"
	entry := `{"kind":"login","url":"https://github.com","fields":{"username":"bot","password":"` + secret + `"}}`

	steps := []struct {
		method, path, tok, body string
		want                    int
		contains                string
	}{
		// Writes and grants need admin.
		{"PUT", "/api/v1/vault/gh", f.write, entry, 403, ""},
		{"PUT", "/api/v1/vault/gh", f.admin, entry, 204, ""},
		{"PUT", "/api/v1/vault/gh", f.admin, `{"kind":"bogus","fields":{"a":"b"}}`, 400, "kind"},
		{"PUT", "/api/v1/vault/gh", f.admin, `{`, 400, ""},
		{"PUT", "/api/v1/vault/gh/grants", f.write, `{"profile":"browser"}`, 403, ""},
		{"PUT", "/api/v1/vault/gh/grants", f.admin, `{"profile":"browser","project":"/src/app"}`, 204, ""},
		{"PUT", "/api/v1/vault/missing/grants", f.admin, `{"profile":"browser"}`, 404, ""},
		{"PUT", "/api/v1/vault/gh/grants", f.admin, `{"profile":"browser","project":"rel"}`, 400, "absolute"},
		{"PUT", "/api/v1/vault/gh/grants", f.admin, `[`, 400, ""},
		// Reading metadata needs read, and never shows a value.
		{"GET", "/api/v1/vault", f.read, "", 200, `"password"`},
		{"DELETE", "/api/v1/vault/gh/grants", f.admin, `{"profile":"browser","project":"/elsewhere"}`, 404, ""},
		{"DELETE", "/api/v1/vault/gh/grants", f.admin, `{"profile":"browser","project":"/src/app"}`, 204, ""},
		{"DELETE", "/api/v1/vault/gh", f.write, "", 403, ""},
		{"DELETE", "/api/v1/vault/gh", f.admin, "", 204, ""},
		{"DELETE", "/api/v1/vault/gh", f.admin, "", 404, ""},
		{"GET", "/api/v1/vault/audit?since=yesterday", f.read, "", 400, "RFC 3339"},
		{"GET", "/api/v1/vault/audit?entry=gh&since=2000-01-01T00:00:00Z", f.read, "", 200, `"action": "delete"`},
	}
	for _, s := range steps {
		code, body := f.do(s.method, s.path, s.tok, s.body)
		if code != s.want || !strings.Contains(body, s.contains) {
			t.Fatalf("%s %s: %d %s, want %d containing %q", s.method, s.path, code, body, s.want, s.contains)
		}
		if strings.Contains(body, secret) {
			t.Fatalf("%s %s returned a value: %s", s.method, s.path, body)
		}
	}

	// The audit names the API caller and records every admin action.
	_, body := f.do("GET", "/api/v1/vault/audit?limit=100", f.read, "")
	var out struct {
		Audit []vault.AuditRecord `json:"audit"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range out.Audit {
		seen[r.Action+"/"+r.Outcome] = true
		if r.Principal != "token:ops" && r.Principal != "token:reader" {
			t.Fatalf("principal: %+v", r)
		}
	}
	for _, want := range []string{"set/ok", "set/error", "grant/ok", "grant/error", "revoke/ok", "revoke/error", "delete/ok", "delete/error", "list/ok"} {
		if !seen[want] {
			t.Errorf("no %s audit row in %v", want, seen)
		}
	}
	if strings.Contains(body, secret) {
		t.Fatal("the audit holds a value")
	}

	// Store failures are internal errors.
	if _, err := f.st.DB().Exec(`DROP TABLE vault_grants; DROP TABLE vault_entries; DROP TABLE vault_audit`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/v1/vault", "/api/v1/vault/audit"} {
		if code, _ := f.do("GET", p, f.read, ""); code != 500 {
			t.Fatalf("%s on a closed store: %d", p, code)
		}
	}
}

func TestVaultActorUnknown(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	if a := vaultActor(r); a.Principal != "unknown" {
		t.Fatal(a)
	}
}
