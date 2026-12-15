package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/config"
	"icaro/internal/doctor"
	"icaro/internal/secrets"
	"icaro/internal/store"
)

type fakeCheckRows struct {
	pending int
	pendErr error
	rows    []*store.RunCheck
	err     error
	before  time.Time
}

func (f *fakeCheckRows) PendingMigrations(context.Context) (int, error) { return f.pending, f.pendErr }
func (f *fakeCheckRows) FailingChecks(_ context.Context, before time.Time) ([]*store.RunCheck, error) {
	f.before = before
	return f.rows, f.err
}

func TestCheckReportsCheck(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	row := func(n string) *store.RunCheck {
		return &store.RunCheck{RunID: "r1", Name: n, Integration: "github", Reporter: "statuses", Error: "HTTP 403"}
	}
	cases := []struct {
		name string
		f    *fakeCheckRows
		sev  doctor.Severity
		want string
	}{
		{"pending", &fakeCheckRows{pending: 1}, doctor.Skipped, "migrations pending"},
		{"pending error", &fakeCheckRows{pendErr: errors.New("x")}, doctor.Skipped, "migrations pending"},
		{"store error", &fakeCheckRows{err: errors.New("boom")}, doctor.Error, "boom"},
		{"none", &fakeCheckRows{}, doctor.OK, "no commit check"},
		{"one", &fakeCheckRows{rows: []*store.RunCheck{row("ci")}}, doctor.Warning, "1 commit check(s)"},
		{"many", &fakeCheckRows{rows: []*store.RunCheck{row("a"), row("b"), row("c"), row("d"), row("e")}}, doctor.Warning, "and 2 more"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := checkReportsCheck(c.f, clock).Run(context.Background())
			if r.Severity != c.sev || !strings.Contains(r.Detail, c.want) {
				t.Fatalf("got %v %q", r.Severity, r.Detail)
			}
			if c.sev == doctor.Warning {
				if !strings.Contains(r.Detail, "ci on run r1 via github.statuses: HTTP 403") && !strings.Contains(r.Detail, "a on run r1") {
					t.Fatal(r.Detail)
				}
				if !c.f.before.Equal(now.Add(-time.Hour)) {
					t.Fatal(c.f.before)
				}
			}
		})
	}
}

func TestCheckReportChecksOnStore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cs := CheckReportChecks(ctx, nil, st, nil)
	if len(cs) != 1 || cs[0].Name != "check reports" {
		t.Fatal(cs)
	}
	if r := cs[0].Run(ctx); r.Severity != doctor.OK {
		t.Fatal(r)
	}
}

type fakeAppCreds map[string]string // "name@host" -> value

func (f fakeAppCreds) ResolveFor(_ context.Context, name, host string) (string, error) {
	if v, ok := f[name+"@"+host]; ok {
		if v == "!" {
			return "", errors.New("store locked")
		}
		return v, nil
	}
	return "", secrets.ErrNotFound
}

// The rerun handler compares a check's App with github.app_id, read for
// the host GitHub's actions go to.
func TestGitHubAppID(t *testing.T) {
	ctx := context.Background()
	creds := fakeAppCreds{"github.app_id@api.github.com": " 2345\n", "github.app_id@ghe.corp.example": "77"}
	cfg := map[string]config.IntegrationConfig{}
	id := githubAppID(creds, func(n string) config.IntegrationConfig { return cfg[n] })
	if got, err := id(ctx); err != nil || got != "2345" {
		t.Fatalf("%q %v", got, err)
	}
	cfg["github"] = config.IntegrationConfig{BaseURL: "https://GHE.corp.example/api/v3"}
	if got, err := id(ctx); err != nil || got != "77" {
		t.Fatalf("GHES: %q %v", got, err)
	}
	cfg["github"] = config.IntegrationConfig{BaseURL: "https://other.example"}
	if got, err := id(ctx); err != nil || got != "" {
		t.Fatalf("none configured: %q %v", got, err)
	}
	creds["github.app_id@other.example"] = "!"
	if _, err := id(ctx); err == nil {
		t.Fatal("a store error is an error")
	}
}

// The GitHub App setup reaches the UI listener through openUI, which says
// so when the App has none.
func TestOpenUIWithoutListener(t *testing.T) {
	a := &App{}
	if _, err := openUI(a); err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Fatal(err)
	}
	uiOpeners.Store(a, func() (string, error) { return "http://127.0.0.1:8787", nil })
	t.Cleanup(func() { uiOpeners.Delete(a) })
	if u, err := openUI(a); err != nil || u != "http://127.0.0.1:8787" {
		t.Fatal(u, err)
	}
}
