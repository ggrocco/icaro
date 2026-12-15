package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/service"
	"icaro/internal/service/updatesvc"
	"icaro/internal/store"
	"icaro/internal/update"
)

// updateMonitor is a fake update monitor for the routes.
type updateMonitor struct {
	st    updatesvc.State
	check error
	sub   chan updatesvc.State
}

func (m *updateMonitor) State(context.Context) (updatesvc.State, error) { return m.st, nil }
func (m *updateMonitor) Check(context.Context) (updatesvc.State, error) { return m.st, m.check }
func (m *updateMonitor) Skip(_ context.Context, v string) (updatesvc.State, error) {
	if v == "bad" {
		return m.st, errors.New(`"bad" is not a release version`)
	}
	m.st.Skipped = v
	return m.st, nil
}

// updateInstaller is a fake installer for the install route.
type updateInstaller struct{ err error }

func (i *updateInstaller) InstallNow(context.Context) error { return i.err }

func (m *updateMonitor) Subscribe(context.Context) (<-chan updatesvc.State, error) { return m.sub, nil }

func TestUpdateREST(t *testing.T) {
	saved := sseKeepAlive
	sseKeepAlive = 20 * time.Millisecond
	t.Cleanup(func() { sseKeepAlive = saved })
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
	srvAPI := New(service.New(service.Options{Store: st, Key: key, LogsDir: t.TempDir(), Log: quiet}), quiet)
	m := &updateMonitor{st: updatesvc.State{Current: "v1.0.0", Latest: "v1.1.0", Available: true}, sub: make(chan updatesvc.State, 1)}
	inst := &updateInstaller{}
	RegisterUpdate(srvAPI, updatesvc.New(m, updatesvc.Policy{Auto: "notify", Channel: "stable", Checks: true},
		update.Install{Mode: update.ModePackageManager, Command: "brew upgrade --cask icaro"}).WithInstaller(inst))
	srv := httptest.NewServer(srvAPI.Handler())
	t.Cleanup(srv.Close)
	reader, rhash, _ := crypto.NewToken()
	admin, ahash, _ := crypto.NewToken()
	if _, err := st.CreateToken(ctx, "reader", rhash, store.ScopeRead); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateToken(ctx, "admin", ahash, store.ScopeAdmin); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, tok, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	code, body := call("GET", "/api/v1/update", reader, "")
	var got updatesvc.Status
	if err := json.Unmarshal([]byte(body), &got); code != 200 || err != nil {
		t.Fatalf("get: %d %s", code, body)
	}
	if !got.Available || got.Latest != "v1.1.0" || got.Policy.Auto != "notify" || got.Install.Command != "brew upgrade --cask icaro" {
		t.Fatalf("status: %+v", got)
	}
	for _, path := range []string{"/api/v1/update/check", "/api/v1/update/skip", "/api/v1/update/install"} {
		if code, _ := call("POST", path, reader, `{}`); code != http.StatusForbidden {
			t.Fatalf("%s needs admin, got %d", path, code)
		}
	}
	if code, body := call("POST", "/api/v1/update/check", admin, ""); code != 200 || !strings.Contains(body, `"latest": "v1.1.0"`) {
		t.Fatalf("check: %d %s", code, body)
	}
	m.check = update.ErrChecksOff
	if code, body := call("POST", "/api/v1/update/check", admin, ""); code != http.StatusConflict || !strings.Contains(body, "update.check") {
		t.Fatalf("checks off: %d %s", code, body)
	}
	m.check = errors.New("dial: refused")
	if code, _ := call("POST", "/api/v1/update/check", admin, ""); code != http.StatusBadGateway {
		t.Fatalf("source down: %d", code)
	}
	if code, body := call("POST", "/api/v1/update/skip", admin, `{"version":"v1.1.0"}`); code != 200 || !strings.Contains(body, `"skipped": "v1.1.0"`) {
		t.Fatalf("skip: %d %s", code, body)
	}
	if code, _ := call("POST", "/api/v1/update/skip", admin, `{"version":"bad"}`); code != http.StatusBadRequest {
		t.Fatalf("bad version: %d", code)
	}
	if code, _ := call("POST", "/api/v1/update/skip", admin, `{`); code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", code)
	}
	if code, body := call("POST", "/api/v1/update/install", admin, ""); code != http.StatusAccepted || !strings.Contains(body, `"latest": "v1.1.0"`) {
		t.Fatalf("install: %d %s", code, body)
	}
	inst.err = fmt.Errorf("%w: it is managed by a package manager", update.ErrNoInstall)
	if code, body := call("POST", "/api/v1/update/install", admin, ""); code != http.StatusConflict || !strings.Contains(body, "package manager") {
		t.Fatalf("cannot install: %d %s", code, body)
	}

	// Events: the state on connect, then each change.
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/update/events", nil)
	req.Header.Set("Authorization", "Bearer "+reader)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(res.Body)
	next := func() string {
		for sc.Scan() {
			if line := sc.Text(); strings.HasPrefix(line, "data: ") {
				return line
			}
		}
		t.Fatal("stream ended")
		return ""
	}
	if first := next(); !strings.Contains(first, `"latest":"v1.1.0"`) {
		t.Fatalf("first event: %s", first)
	}
	m.sub <- updatesvc.State{Current: "v1.0.0", Latest: "v1.2.0", Available: true}
	if ev := next(); !strings.Contains(ev, `"latest":"v1.2.0"`) || !strings.Contains(ev, `"install":{"mode":"package_manager"`) {
		t.Fatalf("change event: %s", ev)
	}
	// Keep-alives flow while nothing changes; a closed subscription ends
	// the stream.
	for sc.Scan() {
		if sc.Text() == ": keep-alive" {
			break
		}
	}
	close(m.sub)
	for sc.Scan() {
	}
}
