package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/doctor"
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
