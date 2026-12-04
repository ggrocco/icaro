package vault

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/mcp"
	"icaro/internal/session"
	"icaro/internal/store"
)

type fixture struct {
	v   *Service
	db  *store.Store
	key *crypto.Key
	ctx context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := crypto.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{v: New(db, key), db: db, key: key, ctx: ctx}
}

var admin = Actor{Principal: "local"}

// session creates a session row of the given kind, profile and status in
// the project rooted at root.
func (f *fixture) session(t *testing.T, kind, profile, status, root string) string {
	t.Helper()
	p, err := f.db.UpsertProject(f.ctx, &store.Project{Name: filepath.Base(root), RootPath: root})
	if err != nil {
		t.Fatal(err)
	}
	r := &store.SessionRow{Kind: kind, ProjectID: p.ID, Profile: profile, Status: status}
	if err := f.db.CreateSession(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func (f *fixture) audit(t *testing.T, flt AuditFilter) []AuditRecord {
	t.Helper()
	rows, err := f.v.Audit(f.ctx, flt)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f *fixture) set(t *testing.T, name string, fields map[string]string) {
	t.Helper()
	if err := f.v.Set(f.ctx, admin, Entry{Name: name, Kind: KindLogin, URL: "https://example.com", Fields: fields}); err != nil {
		t.Fatal(err)
	}
}

// TestSessionConstants pins the copies of the session spine's constants.
func TestSessionConstants(t *testing.T) {
	if sessionKindAgent != session.KindAgent || sessionKindStep != session.KindStep || sessionStatusRunning != session.StatusRunning {
		t.Fatal("vault's session constants drifted from internal/session")
	}
}

func TestGetGrantedAndAudited(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"username": "bot", "password": "hunter2-very-secret"})
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", ""); err != nil {
		t.Fatal(err)
	}
	id := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")

	got, err := f.v.Get(f.ctx, id, "gh", "password")
	if err != nil || got != "hunter2-very-secret" {
		t.Fatalf("get: %q %v", got, err)
	}
	rows := f.audit(t, AuditFilter{Action: ActionGet})
	if len(rows) != 1 {
		t.Fatalf("audit rows: %+v", rows)
	}
	r := rows[0]
	if r.Entry != "gh" || r.Field != "password" || r.SessionID != id || r.Profile != "browser" || r.Project != "/src/app" || r.Principal != "session:"+id || r.Outcome != OutcomeOK {
		t.Fatalf("audit row: %+v", r)
	}

	// A step session of the profile reads it too.
	step := f.session(t, session.KindStep, "browser", session.StatusRunning, "/src/app")
	if _, err := f.v.Get(f.ctx, step, "gh", "username"); err != nil {
		t.Fatal(err)
	}

	// A missing field is an error that names the fields, audited.
	if _, err := f.v.Get(f.ctx, id, "gh", "token"); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "password, username") {
		t.Fatalf("missing field: %v", err)
	}
	if rows := f.audit(t, AuditFilter{Action: ActionGet}); rows[0].Outcome != OutcomeError || rows[0].Field != "token" {
		t.Fatalf("missing field audit: %+v", rows[0])
	}
}

func TestGetDenied(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"password": "hunter2-very-secret"})
	f.set(t, "narrow", map[string]string{"password": "narrow-secret-value"})
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.v.Grant(f.ctx, admin, "narrow", "browser", "/src/app/"); err != nil {
		t.Fatal(err)
	}
	other := f.session(t, session.KindAgent, "claude", session.StatusRunning, "/src/app")
	elsewhere := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/other")
	stopped := f.session(t, session.KindAgent, "browser", session.StatusStopped, "/src/app")
	assist := f.session(t, session.KindAssist, "browser", session.StatusRunning, "/src/app")
	run := f.session(t, session.KindRun, "browser", session.StatusRunning, "/src/app")

	cases := []struct {
		name, session, entry, why string
	}{
		{"other profile", other, "gh", "no grant for profile claude"},
		{"other project", elsewhere, "narrow", "no grant for profile browser in /src/other"},
		{"stopped", stopped, "gh", "session is stopped"},
		{"assistant", assist, "gh", "session kind assist"},
		{"run session", run, "gh", "session kind run"},
		{"unknown session", "nope", "gh", "no such session"},
		{"no session", "", "gh", "no session"},
		{"missing entry", elsewhere, "missing", "no such entry"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, err := f.v.Get(f.ctx, c.session, c.entry, "password")
			if !errors.Is(err, ErrDenied) || v != "" {
				t.Fatalf("got %q %v, want a denial", v, err)
			}
			rows := f.audit(t, AuditFilter{Action: ActionDenied, Limit: 1})
			if len(rows) != 1 || !strings.Contains(rows[0].Reason, c.why) || rows[0].Entry != c.entry || rows[0].Outcome != OutcomeDenied {
				t.Fatalf("denied row: %+v, want reason containing %q", rows, c.why)
			}
		})
	}
	// The narrowed grant matches its project, with the path cleaned.
	inApp := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")
	if v, err := f.v.Get(f.ctx, inApp, "narrow", "password"); err != nil || v != "narrow-secret-value" {
		t.Fatalf("narrow grant: %q %v", v, err)
	}
	// Agents cannot tell a missing entry from an ungranted one.
	_, e1 := f.v.Get(f.ctx, other, "gh", "password")
	_, e2 := f.v.Get(f.ctx, other, "missing", "password")
	if e1.Error() != e2.Error() {
		t.Fatalf("errors differ: %v / %v", e1, e2)
	}
}

// TestGetFailsClosed: when the audit cannot be written, no value leaves.
func TestGetFailsClosed(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"password": "hunter2-very-secret"})
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", ""); err != nil {
		t.Fatal(err)
	}
	id := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")
	if _, err := f.db.DB().ExecContext(f.ctx, `DROP TABLE vault_audit`); err != nil {
		t.Fatal(err)
	}
	v, err := f.v.Get(f.ctx, id, "gh", "password")
	if !errors.Is(err, ErrAudit) || v != "" {
		t.Fatalf("got %q %v, want an audit failure and no value", v, err)
	}
	if _, err := f.v.ListForSession(f.ctx, id); !errors.Is(err, ErrAudit) {
		t.Fatalf("list: %v", err)
	}
}

func TestGetWrongKey(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"password": "hunter2-very-secret"})
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", ""); err != nil {
		t.Fatal(err)
	}
	id := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")
	other, _ := crypto.NewKey()
	v := New(f.db, other)
	if _, err := v.Get(f.ctx, id, "gh", "password"); err == nil || !strings.Contains(err.Error(), "cannot be opened") {
		t.Fatalf("wrong key: %v", err)
	}
	if vals, err := v.Values(f.ctx); err != nil || len(vals) != 0 {
		t.Fatalf("values under a wrong key: %v %v", vals, err)
	}
}

func TestSetValidation(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("x", MaxValue+1)
	many := map[string]string{}
	for i := range MaxFields + 1 {
		many["f"+strings.Repeat("a", i)] = "v"
	}
	bad := []Entry{
		{Name: "1bad", Kind: KindLogin, Fields: map[string]string{"password": "x"}},
		{Name: "ok", Kind: "secret", Fields: map[string]string{"password": "x"}},
		{Name: "ok", Kind: KindLogin, URL: "https://x\n", Fields: map[string]string{"password": "x"}},
		{Name: "ok", Kind: KindLogin},
		{Name: "ok", Kind: KindLogin, Fields: many},
		{Name: "ok", Kind: KindLogin, Fields: map[string]string{"Pass": "x"}},
		{Name: "ok", Kind: KindLogin, Fields: map[string]string{"password": ""}},
		{Name: "ok", Kind: KindLogin, Fields: map[string]string{"password": long}},
	}
	for _, e := range bad {
		if err := f.v.Set(f.ctx, admin, e); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", e.Name, err)
		}
	}
	// Refused writes are audited, without values.
	rows := f.audit(t, AuditFilter{Action: ActionSet})
	if len(rows) != len(bad) || rows[0].Outcome != OutcomeError {
		t.Fatalf("set audit: %+v", rows)
	}
	for _, r := range rows {
		if strings.Contains(r.Reason, long) {
			t.Fatal("a value reached the audit")
		}
	}
	if !slices.Equal(Kinds(), []string{KindLogin, KindToken, KindNote}) {
		t.Fatal(Kinds())
	}
}

func TestAdminLifecycle(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"username": "bot", "password": "hunter2-very-secret"})
	f.set(t, "lonely", map[string]string{"token": "tok-abcdef-123456"})
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", "/src/app"); err != nil {
		t.Fatal(err)
	}
	if err := f.v.Grant(f.ctx, admin, "gh", "codex", ""); err != nil {
		t.Fatal(err)
	}

	list, err := f.v.List(f.ctx, admin)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	gh := list[0]
	if gh.Name != "gh" || !slices.Equal(gh.Fields, []string{"password", "username"}) || len(gh.Grants) != 2 || gh.Grants[0].Profile != "browser" || gh.Grants[0].Project != "/src/app" || gh.CreatedBy != "local" {
		t.Fatalf("info: %+v", gh)
	}
	if un, err := f.v.Ungranted(f.ctx); err != nil || !slices.Equal(un, []string{"lonely"}) {
		t.Fatalf("ungranted: %v %v", un, err)
	}

	vals, err := f.v.Values(f.ctx)
	if err != nil || !slices.Equal(vals, []string{"bot", "hunter2-very-secret", "tok-abcdef-123456"}) {
		t.Fatalf("values: %v %v", vals, err)
	}

	// A session sees only what is granted to it, without values.
	id := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")
	mine, err := f.v.ListForSession(f.ctx, id)
	if err != nil || len(mine) != 1 || mine[0].Name != "gh" || mine[0].Grants != nil {
		t.Fatalf("session list: %+v %v", mine, err)
	}
	stopped := f.session(t, session.KindAgent, "browser", session.StatusStopped, "/src/app")
	if _, err := f.v.ListForSession(f.ctx, stopped); !errors.Is(err, ErrDenied) {
		t.Fatalf("stopped list: %v", err)
	}

	// Grants: bad arguments, missing entries and missing grants.
	if err := f.v.Grant(f.ctx, admin, "gh", "-bad", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", "relative/dir"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := f.v.Grant(f.ctx, admin, "missing", "browser", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := f.v.Revoke(f.ctx, admin, "gh", "browser", "/elsewhere"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := f.v.Revoke(f.ctx, admin, "gh", "-bad", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := f.v.Revoke(f.ctx, admin, "gh", "browser", "/src/app/"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Get(f.ctx, id, "gh", "password"); !errors.Is(err, ErrDenied) {
		t.Fatalf("after revoke: %v", err)
	}

	if err := f.v.Delete(f.ctx, admin, "gh"); err != nil {
		t.Fatal(err)
	}
	if err := f.v.Delete(f.ctx, admin, "gh"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// Every admin action left a row; the trail outlives the entry.
	want := map[string]int{ActionSet: 2, ActionGrant: 5, ActionRevoke: 3, ActionDelete: 2, ActionList: 2}
	for action, n := range want {
		if got := len(f.audit(t, AuditFilter{Action: action})); got != n {
			t.Errorf("%s rows: %d, want %d", action, got, n)
		}
	}
	if rows := f.audit(t, AuditFilter{Entry: "gh", Action: ActionRevoke}); rows[0].Reason != "profile=browser project=/src/app" {
		t.Fatalf("revoke reason: %+v", rows[0])
	}

	if err := f.v.Record(f.ctx, Actor{Principal: "ui", SessionID: id}, ActionDesktop, OutcomeOK, "opened"); err != nil {
		t.Fatal(err)
	}
	if rows := f.audit(t, AuditFilter{Action: ActionDesktop}); len(rows) != 1 || rows[0].SessionID != id {
		t.Fatalf("desktop row: %+v", rows)
	}
}

func TestPrune(t *testing.T) {
	f := newFixture(t)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	defer func() { store.Now = time.Now }()
	store.Now = func() time.Time { return t0 }
	f.set(t, "gh", map[string]string{"password": "hunter2-very-secret"})
	store.Now = func() time.Time { return t0.Add(48 * time.Hour) }
	f.set(t, "gh", map[string]string{"password": "hunter3-very-secret"})
	if n, err := f.v.Prune(f.ctx, 0); err != nil || n != 0 {
		t.Fatalf("zero retention keeps all: %d %v", n, err)
	}
	if n, err := f.v.Prune(f.ctx, 24*time.Hour); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
}

func TestStoreErrors(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"password": "hunter2-very-secret"})
	id := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")
	_ = f.db.Close()
	if _, err := f.v.List(f.ctx, admin); err == nil {
		t.Fatal("list on a closed store")
	}
	if _, err := f.v.ListForSession(f.ctx, id); err == nil {
		t.Fatal("session list on a closed store")
	}
	if _, err := f.v.Get(f.ctx, id, "gh", "password"); err == nil || errors.Is(err, ErrDenied) {
		t.Fatalf("get on a closed store: %v", err)
	}
	if _, err := f.v.Values(f.ctx); err == nil {
		t.Fatal("values on a closed store")
	}
	if _, err := f.v.Ungranted(f.ctx); err == nil {
		t.Fatal("ungranted on a closed store")
	}
	if _, err := f.v.Audit(f.ctx, AuditFilter{}); err == nil {
		t.Fatal("audit on a closed store")
	}
	if err := f.v.Set(f.ctx, admin, Entry{Name: "x", Kind: KindNote, Fields: map[string]string{"notes": "n"}}); err == nil {
		t.Fatal("set on a closed store")
	}
	if err := f.v.Delete(f.ctx, admin, "gh"); err == nil {
		t.Fatal("delete on a closed store")
	}
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", ""); err == nil {
		t.Fatal("grant on a closed store")
	}
	if err := f.v.Revoke(f.ctx, admin, "gh", "browser", ""); err == nil {
		t.Fatal("revoke on a closed store")
	}
}

func TestTools(t *testing.T) {
	f := newFixture(t)
	f.set(t, "gh", map[string]string{"username": "bot", "password": "hunter2-very-secret"})
	if err := f.v.Grant(f.ctx, admin, "gh", "browser", ""); err != nil {
		t.Fatal(err)
	}
	id := f.session(t, session.KindAgent, "browser", session.StatusRunning, "/src/app")
	srv := mcp.NewServer("t", "v", "")
	RegisterSessionTools(srv, f.v)
	c := mcp.InProcess(srv, mcp.Caller{SessionID: id, Principal: "session:" + id, Scope: "write"})

	res, err := c.CallTool(f.ctx, ToolList, map[string]any{})
	if err != nil || res.IsError || !strings.Contains(res.Content[0].Text, `"gh"`) || strings.Contains(res.Content[0].Text, "hunter2") {
		t.Fatalf("list: %+v %v", res, err)
	}
	res, err = c.CallTool(f.ctx, ToolGet, map[string]any{"name": "gh", "field": "password"})
	if err != nil || res.IsError || res.Content[0].Text != "hunter2-very-secret" {
		t.Fatalf("get: %+v %v", res, err)
	}
	res, err = c.CallTool(f.ctx, ToolGet, map[string]any{"name": "nope", "field": "password"})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "not granted") {
		t.Fatalf("denied: %+v %v", res, err)
	}
	// Unknown arguments are refused; the session cannot be passed in.
	if res, err := c.CallTool(f.ctx, ToolGet, map[string]any{"name": "gh", "field": "password", "session": "x"}); err == nil && !res.IsError {
		t.Fatalf("extra argument accepted: %+v", res)
	}

	// A caller that is not a session gets nothing.
	host := mcp.InProcess(srv, mcp.Caller{Principal: "token-ci", Scope: "admin"})
	for _, tool := range []string{ToolList, ToolGet} {
		res, err := host.CallTool(f.ctx, tool, map[string]any{"name": "gh", "field": "password"})
		if tool == ToolList {
			res, err = host.CallTool(f.ctx, tool, nil)
		}
		if err == nil && !res.IsError {
			t.Fatalf("%s from a host caller: %+v", tool, res)
		}
	}

	// Store failures are internal errors, not tool results.
	_ = f.db.Close()
	if res, err := c.CallTool(f.ctx, ToolGet, map[string]any{"name": "gh", "field": "password"}); err == nil && !res.IsError {
		t.Fatalf("get on a closed store: %+v", res)
	}
	if res, err := c.CallTool(f.ctx, ToolList, map[string]any{}); err == nil && !res.IsError {
		t.Fatalf("list on a closed store: %+v", res)
	}
}

func TestOrEmptyArgs(t *testing.T) {
	for _, in := range []string{"", "null"} {
		if string(orEmptyArgs([]byte(in))) != "{}" {
			t.Fatal(in)
		}
	}
	if string(orEmptyArgs([]byte(`{"a":1}`))) != `{"a":1}` {
		t.Fatal("kept")
	}
}

// TestProjectlessAndCorrupt covers a session whose project row is gone and
// an entry whose sealed fields are not an object.
func TestProjectlessAndCorrupt(t *testing.T) {
	f := newFixture(t)
	r := &store.SessionRow{Kind: session.KindAgent, ProjectID: "gone", Profile: "browser", Status: session.StatusRunning}
	if err := f.db.CreateSession(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	f.set(t, "narrow", map[string]string{"password": "narrow-secret-value"})
	if err := f.v.Grant(f.ctx, admin, "narrow", "browser", "/src/app"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Get(f.ctx, r.ID, "narrow", "password"); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if rows := f.audit(t, AuditFilter{Action: ActionDenied}); !strings.HasSuffix(rows[0].Reason, "in no project") {
		t.Fatalf("reason: %+v", rows[0])
	}

	ct, err := f.key.Seal([]byte("not json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.PutVaultEntry(f.ctx, &store.VaultEntryRow{Name: "bad", Kind: KindNote, FieldsCT: ct}); err != nil {
		t.Fatal(err)
	}
	if err := f.v.Grant(f.ctx, admin, "bad", "browser", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Get(f.ctx, r.ID, "bad", "notes"); err == nil || errors.Is(err, ErrDenied) {
		t.Fatalf("corrupt entry: %v", err)
	}
	if vals, err := f.v.Values(f.ctx); err != nil || !slices.Equal(vals, []string{"narrow-secret-value"}) {
		t.Fatalf("values skip the corrupt entry: %v %v", vals, err)
	}
}
