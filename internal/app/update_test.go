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
	"icaro/internal/store"
	"icaro/internal/update"
)

type stateFunc func(context.Context) (update.State, error)

func (f stateFunc) State(ctx context.Context) (update.State, error) { return f(ctx) }

func TestUpdateCheck(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	on := config.UpdateConfig{Check: true, Auto: config.UpdateNotify}
	for _, tc := range []struct {
		name string
		cfg  config.UpdateConfig
		st   update.State
		err  error
		sev  doctor.Severity
		want string
	}{
		{"off", config.UpdateConfig{Check: false, Auto: config.UpdateNotify}, update.State{}, nil, doctor.Skipped, "off"},
		{"auto off", config.UpdateConfig{Check: true, Auto: config.UpdateOff}, update.State{}, nil, doctor.Skipped, "off"},
		{"unreadable", on, update.State{}, errors.New("stopped"), doctor.Warning, "cannot read"},
		{"never", on, update.State{Current: "v1"}, nil, doctor.OK, "no update check has run yet"},
		{"available", on, update.State{Current: "v1.0.0", Latest: "v1.1.0", Available: true, LastSuccess: now}, nil, doctor.OK, "v1.1.0 is available"},
		{"current", on, update.State{Current: "v1.1.0", Latest: "v1.1.0", LastSuccess: now}, nil, doctor.OK, "up to date"},
		{"stale", on, update.State{Current: "v1", LastSuccess: now.Add(-8 * 24 * time.Hour), LastError: "dial: refused"}, nil, doctor.Warning, "the last one failed: dial: refused"},
		{"stale no error", on, update.State{Current: "v1", LastSuccess: now.Add(-8 * 24 * time.Hour)}, nil, doctor.Warning, "since 2026-12-07"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := UpdateCheck(tc.cfg, stateFunc(func(context.Context) (update.State, error) { return tc.st, tc.err }), func() time.Time { return now })
			r := c.Run(context.Background())
			if r.Severity != tc.sev || !strings.Contains(r.Detail, tc.want) {
				t.Fatalf("%s: %s", r.Severity, r.Detail)
			}
		})
	}
}

func TestUpdateStore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	s := updateStore{st}
	if raw, err := s.LoadState(ctx); err != nil || raw != "{}" {
		t.Fatalf("empty: %q %v", raw, err)
	}
	if err := s.SaveState(ctx, `{"latest":"v2"}`); err != nil {
		t.Fatal(err)
	}
	if raw, err := s.LoadState(ctx); err != nil || raw != `{"latest":"v2"}` {
		t.Fatalf("saved: %q %v", raw, err)
	}
	_ = st.Close()
	if _, err := s.LoadState(ctx); err == nil {
		t.Fatal("a closed store fails")
	}
}
