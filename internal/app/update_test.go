package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/autostart"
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
		{"rolled back", on, update.State{Current: "v1.0.0", LastInstall: update.InstallRecord{Version: "v1.1.0", Outcome: update.OutcomeRolledBack, Error: "no answer"}}, nil, doctor.Warning, "v1.1.0 was rolled back to v1.0.0: no answer"},
		{"rolled back, checks off", config.UpdateConfig{Auto: config.UpdateOff}, update.State{Current: "v1.0.0", LastInstall: update.InstallRecord{Version: "v1.1.0", Outcome: update.OutcomeRolledBack}}, nil, doctor.Warning, "rolled back"},
		{"installed later", on, update.State{Current: "v1.1.0", LastSuccess: now, LastInstall: update.InstallRecord{Version: "v1.1.0", Outcome: update.OutcomeRolledBack}}, nil, doctor.OK, "up to date"},
		{"deferred", config.UpdateConfig{Check: true, Auto: config.UpdateInstall, MaxDefer: time.Hour}, update.State{Current: "v1.0.0", Pending: "v1.1.0", PendingSince: now.Add(-2 * time.Hour), Waiting: "a person"}, nil, doctor.Warning, "waiting for a person"},
		{"deferred, no reason", config.UpdateConfig{Check: true, Auto: config.UpdateInstall, MaxDefer: time.Hour}, update.State{Current: "v1.0.0", Pending: "v1.1.0", PendingSince: now.Add(-2 * time.Hour)}, nil, doctor.Warning, "staged since"},
		{"staged", config.UpdateConfig{Check: true, Auto: config.UpdateInstall, MaxDefer: time.Hour}, update.State{Current: "v1.0.0", Pending: "v1.1.0", PendingSince: now, Waiting: "a quiet moment", LastSuccess: now}, nil, doctor.OK, "staged, waiting for a quiet moment"},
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

func TestUpdateHandoffStore(t *testing.T) {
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
	if err := s.MoveHandoff(ctx, "", update.HandoffActive, `{"to":"v2"}`); err != nil {
		t.Fatal(err)
	}
	if state, rec, err := s.LoadHandoff(ctx); err != nil || state != update.HandoffActive || rec != `{"to":"v2"}` {
		t.Fatalf("%q %q %v", state, rec, err)
	}
	_ = st.Close()
	if _, _, err := s.LoadHandoff(ctx); err == nil {
		t.Fatal("a closed store fails")
	}
}

type busyFunc func(time.Time) (store.UpdateBusy, error)

func (f busyFunc) UpdateBusy(_ context.Context, since time.Time) (store.UpdateBusy, error) {
	return f(since)
}

func TestUpdateQuiet(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	var since time.Time
	b := store.UpdateBusy{}
	viewers, terminals := 0, 0
	q := updateQuiet(busyFunc(func(s time.Time) (store.UpdateBusy, error) { since = s; return b, nil }),
		func() int { return viewers }, func() int { return terminals }, func() time.Time { return now })
	if busy, err := q(context.Background()); err != nil || len(busy) != 0 || !since.Equal(now.Add(-youngStep)) {
		t.Fatalf("quiet: %v %v %v", busy, err, since)
	}
	b = store.UpdateBusy{ChatTurns: 1, BotTurns: 2, AgentSteps: 1, YoungSteps: 3}
	viewers, terminals = 1, 2
	busy, err := q(context.Background())
	if want := "1 assistant turn, 2 bot turns, 1 agent step, 3 steps that just started, 1 desktop viewer, 2 attached terminals"; err != nil || strings.Join(busy, ", ") != want {
		t.Fatalf("busy: %q %v", strings.Join(busy, ", "), err)
	}
	fail := updateQuiet(busyFunc(func(time.Time) (store.UpdateBusy, error) { return b, errors.New("db") }), func() int { return 0 }, func() int { return 0 }, time.Now)
	if _, err := fail(context.Background()); err == nil {
		t.Fatal("a store error is returned")
	}
}

func TestServiceManaged(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	for _, tc := range []struct {
		goos string
		env  map[string]string
		want bool
	}{
		{"linux", map[string]string{"INVOCATION_ID": "abc"}, true},
		{"linux", nil, false},
		{"darwin", map[string]string{"XPC_SERVICE_NAME": autostart.Label}, true},
		{"darwin", map[string]string{"XPC_SERVICE_NAME": "com.apple.Terminal"}, false},
		{"windows", map[string]string{"INVOCATION_ID": "abc"}, false},
	} {
		if got := serviceManaged(tc.goos, env(tc.env)); got != tc.want {
			t.Fatalf("%s %v: %v", tc.goos, tc.env, got)
		}
	}
}

func TestWatcherArgs(t *testing.T) {
	rec := update.HandoffRecord{From: "v1.0.0", To: "v1.1.0", Snapshot: "/h/backups/icaro-v1.0.0.db"}
	got := strings.Join(watcherArgs("/h", []string{"--config", "/c.yaml"}, "/bin/icaro", rec, true), " ")
	if want := "--config /c.yaml --home /h update --watch-handoff --from v1.0.0 --to v1.1.0 --exe /bin/icaro --snapshot /h/backups/icaro-v1.0.0.db --service"; got != want {
		t.Fatalf("%s", got)
	}
	got = strings.Join(watcherArgs("/h", []string{"--home", "/other"}, "/bin/icaro", update.HandoffRecord{From: "v1", To: "v2"}, false), " ")
	if want := "--home /other update --watch-handoff --from v1 --to v2 --exe /bin/icaro"; got != want {
		t.Fatalf("%s", got)
	}
}
