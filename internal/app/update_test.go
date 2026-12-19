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
	ours := "0::/user.slice/user-1000.slice/user@1000.service/app.slice/" + autostart.SystemdUnit + "\n"
	// A CI runner, or a shell another service started: the daemon
	// inherits that unit's INVOCATION_ID but runs in its cgroup.
	runner := "0::/system.slice/actions.runner.acme.runner-1.service\n"
	v1 := "12:pids:/user.slice\n1:name=systemd:/user.slice/user-1000.slice/user@1000.service/" + autostart.SystemdUnit + "\n"
	for _, tc := range []struct {
		goos   string
		env    map[string]string
		cgroup string
		err    error
		want   bool
	}{
		{"linux", map[string]string{"INVOCATION_ID": "abc"}, ours, nil, true},
		{"linux", map[string]string{"INVOCATION_ID": "abc"}, v1, nil, true},
		{"linux", map[string]string{"INVOCATION_ID": "abc"}, runner, nil, false},
		{"linux", map[string]string{"INVOCATION_ID": "abc"}, "", errors.New("no /proc"), false},
		{"linux", nil, ours, nil, false},
		{"darwin", map[string]string{"XPC_SERVICE_NAME": autostart.Label}, "", nil, true},
		{"darwin", map[string]string{"XPC_SERVICE_NAME": "com.apple.Terminal"}, "", nil, false},
		{"windows", map[string]string{"INVOCATION_ID": "abc"}, ours, nil, false},
	} {
		cgroup := func() (string, error) { return tc.cgroup, tc.err }
		if got := serviceManaged(tc.goos, env(tc.env), cgroup); got != tc.want {
			t.Fatalf("%s %v %q: %v", tc.goos, tc.env, tc.cgroup, got)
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

// Only a daemon something brings back after the handoff installs on its
// own: one started detached (or by the login service, TestServiceManaged).
func TestInstallerConfigAutoHandoff(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("XPC_SERVICE_NAME", "")
	cfg := testConfig(t, "")
	a := &App{Cfg: cfg, Log: discardLog(), Layout: cfg.Layout()}
	src := update.NewSource("", nil)
	defer func(d bool) { Detached = d }(Detached)
	for _, detached := range []bool{false, true} {
		Detached = detached
		if got := installerConfig(a, nil, src, nil, "/bin/icaro", update.Install{}).AutoHandoff; got != detached {
			t.Fatalf("detached %v: AutoHandoff %v", detached, got)
		}
	}
}
