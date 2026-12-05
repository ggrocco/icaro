package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/bots"
	"icaro/internal/crypto"
	"icaro/internal/service"
	"icaro/internal/service/botsvc"
	"icaro/internal/store"
)

func newBotFixture(t *testing.T) (*vaultFixture, *store.Store) {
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
	RegisterBots(s, botsvc.New(bots.New(st, []string{"claude", "codex"})))
	f := &vaultFixture{t: t, st: st}
	f.srv = httptest.NewServer(s.Handler())
	t.Cleanup(f.srv.Close)
	for _, tok := range []struct {
		name, scope string
		dst         *string
	}{{"writer", store.ScopeWrite, &f.write}, {"reader", store.ScopeRead, &f.read}} {
		plain, hash, _ := crypto.NewToken()
		if _, err := st.CreateToken(ctx, tok.name, hash, tok.scope); err != nil {
			t.Fatal(err)
		}
		*tok.dst = plain
	}
	return f, st
}

func TestBotRoutes(t *testing.T) {
	f, st := newBotFixture(t)
	steps := []struct {
		method, path, tok, body string
		code                    int
		want                    string
	}{
		{"GET", "/api/v1/bots", f.read, "", 200, `{"bots":[]}`},
		// Only write scope manages bots.
		{"POST", "/api/v1/bots", f.read, `{"name":"billing","profile":"claude"}`, 403, ""},
		{"POST", "/api/v1/bots", f.write, `{"name":"billing","display_name":"Billing","profile":"claude","instructions":"Be brief."}`, 201, `"name":"billing"`},
		{"POST", "/api/v1/bots", f.write, `{"name":"billing","profile":"claude"}`, 409, "already exists"},
		{"POST", "/api/v1/bots", f.write, `{"name":"Bad","profile":"claude"}`, 400, "lowercase"},
		{"POST", "/api/v1/bots", f.write, `{"name":"ops","profile":"shell"}`, 400, "bots.profiles"},
		{"POST", "/api/v1/bots", f.write, `{"name":`, 400, ""},
		{"POST", "/api/v1/bots", f.write, `{"name":"support","profile":"codex"}`, 201, `"status":"active"`},
		{"GET", "/api/v1/bots/billing", f.read, "", 200, `"instructions":"Be brief."`},
		{"GET", "/api/v1/bots/nope", f.read, "", 404, ""},
		{"PATCH", "/api/v1/bots/billing", f.read, `{"description":"x"}`, 403, ""},
		{"PATCH", "/api/v1/bots/billing", f.write, `{"description":"Vendor invoices","profile":"codex"}`, 200, `"profile":"codex"`},
		{"PATCH", "/api/v1/bots/billing", f.write, `{"profile":"shell"}`, 400, ""},
		{"PATCH", "/api/v1/bots/billing", f.write, `{"description":`, 400, ""},
		{"PATCH", "/api/v1/bots/nope", f.write, `{}`, 404, ""},
		{"POST", "/api/v1/bots/support/pause", f.read, "", 403, ""},
		{"POST", "/api/v1/bots/support/pause", f.write, "", 200, `"status":"paused"`},
		{"POST", "/api/v1/bots/support/archive", f.write, "", 200, `"status":"archived"`},
		{"POST", "/api/v1/bots/support/resume", f.write, "", 409, "archived"},
		{"PATCH", "/api/v1/bots/support", f.write, `{"description":"x"}`, 409, "read-only"},
		{"POST", "/api/v1/bots/support/explode", f.write, "", 400, "unknown bot action"},
		{"POST", "/api/v1/bots/billing/reset-login", f.read, "", 403, ""},
		{"POST", "/api/v1/bots/billing/reset-login", f.write, "", 200, `{"changed":[]}`},
		{"POST", "/api/v1/bots/support/reset-login", f.write, "", 409, "read-only"},
		{"POST", "/api/v1/bots/nope/reset-login", f.write, "", 404, ""},
		{"GET", "/api/v1/bots", f.read, "", 200, `"name":"billing"`},
		{"DELETE", "/api/v1/bots/billing", f.read, "", 403, ""},
		{"DELETE", "/api/v1/bots/billing", f.write, "", 204, ""},
		{"DELETE", "/api/v1/bots/billing", f.write, "", 404, ""},
	}
	for i, s := range steps {
		code, body := f.do(s.method, s.path, s.tok, s.body)
		var compact bytes.Buffer
		if json.Compact(&compact, []byte(body)) == nil {
			body = compact.String()
		}
		if code != s.code || !strings.Contains(body, s.want) {
			t.Fatalf("step %d %s %s: %d %s", i, s.method, s.path, code, body)
		}
	}

	// Archived bots are listed only with all=true.
	code, body := f.do("GET", "/api/v1/bots", f.read, "")
	if code != 200 || strings.Contains(body, "support") {
		t.Fatalf("archived bots are hidden by default: %s", body)
	}
	code, body = f.do("GET", "/api/v1/bots?all=true", f.read, "")
	var out struct {
		Bots []botsvc.Bot `json:"bots"`
	}
	if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil || len(out.Bots) != 1 || out.Bots[0].Status != bots.StatusArchived {
		t.Fatalf("%d %s %v", code, body, err)
	}

	// A store failure is a server error, not a client one.
	_ = st.Close()
	if code, _ := f.do("GET", "/api/v1/bots", f.read, ""); code != http.StatusInternalServerError && code != http.StatusUnauthorized {
		t.Fatalf("a closed store: %d", code)
	}
}
