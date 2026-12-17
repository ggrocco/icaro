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
	"icaro/internal/computer"
	"icaro/internal/config"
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
	m := bots.New(st, []string{"claude", "codex"})
	in := bots.NewInbox(bots.InboxOptions{Store: st, Config: &config.Config{}}) // not run: messages stay queued
	m.SetInbox(in)
	m.SetComputers(botComputers{}, []string{"web"})
	svc := botsvc.New(m, in)
	svc.SetComputers(botComputers{})
	RegisterBots(s, svc)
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

// botComputers stands in for computer.Manager.
type botComputers struct{}

func (botComputers) Get(_ context.Context, o computer.Owner) (*computer.Computer, error) {
	return &computer.Computer{OwnerKind: o.Kind, OwnerID: o.ID, Profile: "web", Status: store.ComputerStopped}, nil
}
func (botComputers) Stop(context.Context, computer.Owner) error { return nil }
func (botComputers) StopBot(context.Context, string) error      { return nil }
func (botComputers) ResetBot(context.Context, string) error     { return nil }
func (botComputers) Tabs(context.Context, computer.Owner) ([]computer.Tab, error) {
	return []computer.Tab{{TabInfo: computer.TabInfo{Tab: "t1", Origin: "https://shop.example", State: "open"}, Thread: "th_1"}}, nil
}
func (botComputers) ReadLog(_ computer.Owner, n int, thread string) ([]computer.LogLine, error) {
	if n == 3 {
		return nil, nil
	}
	return []computer.LogLine{{Tool: computer.ToolBrowserOpen, Thread: thread, Step: n, Outcome: "ok"}}, nil
}

func TestBotRoutes(t *testing.T) {
	f, st := newBotFixture(t)
	steps := []struct {
		method, path, tok, body string
		code                    int
		want                    string
	}{
		{"GET", "/api/v1/bots", f.read, "", 200, `{"bots":[],"computer_profiles":["web"],"profiles":["claude","codex"]}`},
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
		// A bot's computer (ADR 0053).
		{"POST", "/api/v1/bots", f.write, `{"name":"scout","profile":"claude","computer":"lan"}`, 400, "computers.profiles"},
		{"POST", "/api/v1/bots", f.write, `{"name":"scout","profile":"claude","computer":"web"}`, 201, `"computer":"web"`},
		{"GET", "/api/v1/bots/scout/computer", f.read, "", 200, `"status":"stopped"`},
		{"GET", "/api/v1/bots/billing/computer", f.read, "", 400, "has no computer"},
		{"POST", "/api/v1/bots/scout/computer/stop", f.read, "", 403, ""},
		{"POST", "/api/v1/bots/scout/computer/stop", f.write, "", 204, ""},
		{"POST", "/api/v1/bots/scout/computer/reset", f.read, "", 403, ""},
		{"POST", "/api/v1/bots/scout/computer/reset", f.write, "", 204, ""},
		{"POST", "/api/v1/bots/billing/computer/reset", f.write, "", 400, "has no computer"},
		{"POST", "/api/v1/bots/scout/computer/explode", f.write, "", 404, ""},
		// Its panel: every thread's tabs and the browser log.
		{"GET", "/api/v1/bots/scout/computer/tabs", f.read, "", 200, `{"tabs":[{"tab":"t1","origin":"https://shop.example","state":"open","thread":"th_1",`},
		{"GET", "/api/v1/bots/billing/computer/tabs", f.read, "", 400, "has no computer"},
		{"GET", "/api/v1/bots/scout/computer/log", f.read, "", 200, `{"lines":[{"time":"0001-01-01T00:00:00Z","tool":"browser_open","step":100,"outcome":"ok"}]}`},
		{"GET", "/api/v1/bots/scout/computer/log?limit=7&thread=th_1", f.read, "", 200, `"thread":"th_1","tool":"browser_open","step":7`},
		{"GET", "/api/v1/bots/scout/computer/log?limit=3", f.read, "", 200, `{"lines":[]}`},
		{"GET", "/api/v1/bots/scout/computer/log?limit=-1", f.read, "", 400, "negative"},
		{"GET", "/api/v1/bots/billing/computer/log", f.read, "", 400, "has no computer"},
		{"PATCH", "/api/v1/bots/scout", f.write, `{"computer":""}`, 200, `"name":"scout"`},
		{"GET", "/api/v1/bots/scout/computer", f.read, "", 400, "has no computer"},
		{"DELETE", "/api/v1/bots/scout", f.write, "", 204, ""},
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

func TestBotInboxRoutes(t *testing.T) {
	f, _ := newBotFixture(t)
	decode := func(body string, v any) {
		t.Helper()
		if err := json.Unmarshal([]byte(body), v); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
	}
	if code, body := f.do("POST", "/api/v1/bots", f.write, `{"name":"billing","profile":"claude"}`); code != 201 {
		t.Fatalf("%d %s", code, body)
	}
	code, body := f.do("POST", "/api/v1/bots/billing/messages", f.write, `{"text":"hello"}`)
	var sent botsvc.SendResult
	decode(body, &sent)
	if code != 201 || sent.Message.Actor != "token:writer" || sent.Thread.Kind != bots.ThreadMain {
		t.Fatalf("send: %d %s", code, body)
	}
	code, body = f.do("POST", "/api/v1/bots/billing/messages", f.write, `{"text":"task","thread":"new","title":"Invoices"}`)
	var task botsvc.SendResult
	decode(body, &task)
	if code != 201 || task.Thread.Title != "Invoices" {
		t.Fatalf("send to a new thread: %d %s", code, body)
	}
	d, th := "/api/v1/bots/billing/deliveries/"+sent.Delivery.ID, "/api/v1/bots/billing/threads/"+task.Thread.ID
	steps := []struct {
		method, path, tok, body string
		code                    int
		want                    string
	}{
		{"POST", "/api/v1/bots/billing/messages", f.read, `{"text":"x"}`, 403, ""},
		{"POST", "/api/v1/bots/billing/messages", f.write, `{"text":""}`, 400, "empty"},
		{"POST", "/api/v1/bots/billing/messages", f.write, `{"text":`, 400, ""},
		{"POST", "/api/v1/bots/nope/messages", f.write, `{"text":"x"}`, 404, ""},
		{"GET", "/api/v1/bots/billing/threads", f.read, "", 200, `"title":"Invoices"`},
		{"GET", "/api/v1/bots/nope/threads", f.read, "", 404, ""},
		{"GET", th, f.read, "", 200, `"body":"task"`},
		{"GET", "/api/v1/bots/billing/threads/t_none", f.read, "", 404, ""},
		{"GET", "/api/v1/bots/billing/deliveries?status=queued,running&limit=10", f.read, "", 200, `"status":"queued"`},
		{"GET", "/api/v1/bots/billing/deliveries?status=done", f.read, "", 400, "unknown delivery status"},
		{"GET", "/api/v1/bots/billing/deliveries?status=cancelled", f.read, "", 200, `{"deliveries":[]}`},
		{"GET", "/api/v1/bots/nope/deliveries", f.read, "", 404, ""},
		{"GET", "/api/v1/bot-deliveries?origin=person&status=queued&status=running", f.read, "", 200, `"bot":"billing"`},
		{"GET", "/api/v1/bot-deliveries?origin=workflow", f.read, "", 200, `{"deliveries":[]}`},
		{"GET", "/api/v1/bot-deliveries?origin=robot", f.read, "", 400, "unknown origin"},
		{"GET", "/api/v1/bot-deliveries?thread=main", f.read, "", 400, "through its bot"},
		{"GET", d, f.read, "", 200, `"body":"hello"`},
		{"GET", "/api/v1/bots/billing/deliveries/d_none", f.read, "", 404, ""},
		{"POST", d + "/cancel", f.read, "", 403, ""},
		{"POST", d + "/cancel", f.write, "", 200, `"error":"cancelled by token:writer"`},
		{"POST", d + "/cancel", f.write, "", 409, "cannot be cancelled"},
		{"POST", "/api/v1/bots/billing/deliveries/d_none/cancel", f.write, "", 404, ""},
		{"POST", d + "/retry", f.read, "", 403, ""},
		{"POST", d + "/retry", f.write, "", 201, `"body":"hello"`},
		{"POST", "/api/v1/bots/billing/deliveries/d_none/retry", f.write, "", 404, ""},
		{"POST", th + "/close", f.read, "", 403, ""},
		{"POST", th + "/close", f.write, "", 200, `"status":"closed"`},
		{"POST", th + "/close", f.write, "", 409, "already closed"},
		{"POST", "/api/v1/bots/nope/threads/t/close", f.write, "", 404, ""},
		{"GET", "/api/v1/bots/billing/threads", f.read, "", 200, `"kind":"main"`},
		{"GET", "/api/v1/bots/billing/threads?all=true", f.read, "", 200, `"status":"closed"`},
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
	if _, body := f.do("GET", "/api/v1/bots/billing/threads", f.read, ""); strings.Contains(body, "Invoices") {
		t.Fatalf("a closed thread is listed only with all=true: %s", body)
	}
}
