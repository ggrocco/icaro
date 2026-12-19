package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// memHandoffs is a HandoffStore in memory, moved by compare-and-set.
type memHandoffs struct {
	state, record string
	loadErr       error
	moveErr       error
	moves         []string
}

func (h *memHandoffs) LoadHandoff(context.Context) (string, string, error) {
	return h.state, h.record, h.loadErr
}

func (h *memHandoffs) MoveHandoff(_ context.Context, from, to, record string) error {
	h.moves = append(h.moves, from+">"+to)
	if h.moveErr != nil {
		return h.moveErr
	}
	if h.state != from {
		return errors.New("handoff moved")
	}
	h.state, h.record = to, record
	return nil
}

func TestHandoff(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var calls []string
	var spawned HandoffRecord
	cfg := func(h *memHandoffs, fail string) HandoffConfig {
		step := func(name string) error {
			calls = append(calls, name)
			if name == fail {
				return errors.New(name + " failed")
			}
			return nil
		}
		return HandoffConfig{
			Store: h,
			Snapshot: func(_ context.Context, from string) (string, error) {
				return "/b/icaro-" + from + ".db", step("snapshot")
			},
			Check:    func(context.Context) error { return step("check") },
			Swap:     func() error { return step("swap") },
			Rollback: func() error { return step("rollback") },
			Spawn:    func(rec HandoffRecord) error { spawned = rec; return step("spawn") },
			Now:      func() time.Time { return at },
		}
	}

	h := &memHandoffs{}
	if err := Handoff(ctx, cfg(h, ""), "v1.0.0", "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	var rec HandoffRecord
	if err := json.Unmarshal([]byte(h.record), &rec); err != nil || h.state != HandoffActive || rec.To != "v1.1.0" || !rec.At.Equal(at) {
		t.Fatalf("recorded: %q %q %v", h.state, h.record, err)
	}
	if strings.Join(calls, ",") != "snapshot,check,swap,spawn" || spawned.Snapshot != "/b/icaro-v1.0.0.db" || spawned.From != "v1.0.0" {
		t.Fatalf("steps %v, spawned %+v", calls, spawned)
	}

	// A handoff already running is not started twice.
	calls = nil
	if err := Handoff(ctx, cfg(h, ""), "v1.0.0", "v1.1.0"); err == nil || len(calls) != 0 {
		t.Fatalf("second handoff: %v %v", err, calls)
	}

	// Each failure undoes what was done and clears the handoff.
	for fail, want := range map[string]string{
		"snapshot": "snapshot",
		"check":    "snapshot,check",
		"swap":     "snapshot,check,swap",
		"spawn":    "snapshot,check,swap,spawn,rollback",
	} {
		calls = nil
		h := &memHandoffs{}
		err := Handoff(ctx, cfg(h, fail), "v1.0.0", "v1.1.0")
		if err == nil || !strings.Contains(err.Error(), fail+" failed") || h.state != "" || strings.Join(calls, ",") != want {
			t.Fatalf("%s: %v state %q calls %v", fail, err, h.state, calls)
		}
	}
	// A failed rollback and a failed undo are both reported.
	c := cfg(&memHandoffs{}, "spawn")
	c.Rollback = func() error { return errors.New("rollback failed") }
	if err := Handoff(ctx, c, "v1", "v2"); err == nil || !strings.Contains(err.Error(), "rollback failed") {
		t.Fatal(err)
	}
	// Without a check (a forced install) the swap follows the snapshot.
	calls = nil
	c = cfg(&memHandoffs{}, "")
	c.Check = nil
	if err := Handoff(ctx, c, "v1", "v2"); err != nil || strings.Join(calls, ",") != "snapshot,swap,spawn" {
		t.Fatal(err, calls)
	}
	stuck := &memHandoffs{}
	c = cfg(stuck, "swap")
	c.Store = &undoFails{stuck}
	if err := Handoff(ctx, c, "v1", "v2"); err == nil || !strings.Contains(err.Error(), "cannot clear") {
		t.Fatal(err)
	}
}

// undoFails records a handoff but cannot clear it.
type undoFails struct{ *memHandoffs }

func (u *undoFails) MoveHandoff(ctx context.Context, from, to, record string) error {
	if to == "" {
		return errors.New("cannot clear")
	}
	return u.memHandoffs.MoveHandoff(ctx, from, to, record)
}

func handoffRecord(t *testing.T, rec HandoffRecord) string {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReconcile(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		current string
		state   string
		rec     HandoffRecord
		marker  *HandoffRecord
		want    InstallRecord
		failed  string
	}{
		{name: "nothing", current: "v1.1.0"},
		{name: "came up", current: "v1.1.0", state: HandoffActive, rec: HandoffRecord{From: "v1.0.0", To: "1.1.0"},
			want: InstallRecord{Version: "1.1.0", From: "v1.0.0", Outcome: OutcomeInstalled, At: at}},
		{name: "came back old", current: "v1.0.0", state: HandoffActive, rec: HandoffRecord{From: "v1.0.0", To: "v1.1.0"},
			want:   InstallRecord{Version: "v1.1.0", From: "v1.0.0", Outcome: OutcomeRolledBack, Error: "the daemon came back on v1.0.0, not v1.1.0", At: at},
			failed: "v1.1.0"},
		{name: "watcher rolled back", current: "v1.0.0", state: HandoffActive, rec: HandoffRecord{From: "v1.0.0", To: "v1.1.0"},
			marker: &HandoffRecord{From: "v1.0.0", To: "v1.1.0", Error: "no answer"},
			want:   InstallRecord{Version: "v1.1.0", From: "v1.0.0", Outcome: OutcomeRolledBack, Error: "no answer", At: at},
			failed: "v1.1.0"},
		{name: "marker only", current: "v1.0.0", marker: &HandoffRecord{From: "v1.0.0", To: "v1.1.0"},
			want:   InstallRecord{Version: "v1.1.0", From: "v1.0.0", Outcome: OutcomeRolledBack, Error: "the new daemon did not come up", At: at},
			failed: "v1.1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _, _ := startMonitor(t, MonitorConfig{Current: tc.current})
			if _, err := m.Edit(ctx, func(s *State) { s.Pending, s.Waiting = "v1.1.0", WaitQuiet }); err != nil {
				t.Fatal(err)
			}
			runDir := t.TempDir()
			if tc.marker != nil {
				if err := WriteRollbackMarker(runDir, *tc.marker); err != nil {
					t.Fatal(err)
				}
			}
			h := &memHandoffs{state: tc.state, record: handoffRecord(t, tc.rec)}
			if err := Reconcile(ctx, m, h, runDir, at); err != nil {
				t.Fatal(err)
			}
			st, _ := m.State(ctx)
			if st.LastInstall != tc.want || st.Failed != tc.failed {
				t.Fatalf("state: %+v", st)
			}
			if tc.want.Outcome != "" && st.Pending != "" {
				t.Fatalf("a settled install is no longer pending: %+v", st)
			}
			if h.state != "" {
				t.Fatalf("handoff not cleared: %q", h.state)
			}
			if _, err := os.Stat(filepath.Join(runDir, RollbackMarker)); !os.IsNotExist(err) {
				t.Fatalf("marker left: %v", err)
			}
		})
	}
}

func TestReconcileErrors(t *testing.T) {
	ctx := context.Background()
	m, _, _, stop := startMonitor(t, MonitorConfig{Current: "v1.0.0"})
	if err := Reconcile(ctx, m, &memHandoffs{loadErr: errors.New("db down")}, t.TempDir(), t0); err == nil {
		t.Fatal("load error")
	}
	h := &memHandoffs{state: HandoffActive, record: `{"to":"v1.0.0"}`, moveErr: errors.New("cas")}
	if err := Reconcile(ctx, m, h, t.TempDir(), t0); err == nil {
		t.Fatal("move error")
	}
	// A marker that cannot be removed is reported.
	runDir := t.TempDir()
	if err := WriteRollbackMarker(runDir, HandoffRecord{From: "v1", To: "v2"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runDir, 0o500); err != nil { //nolint:gosec // the test needs a read-only dir
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runDir, 0o700) }) //nolint:gosec // restore for cleanup
	if os.Getuid() != 0 {
		if err := Reconcile(ctx, m, &memHandoffs{}, runDir, t0); err == nil {
			t.Fatal("marker removal error")
		}
	}
	// A stopped monitor cannot record anything.
	stop()
	if err := Reconcile(ctx, m, &memHandoffs{state: HandoffActive, record: `{"to":"v2"}`}, t.TempDir(), t0); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
}

func TestSnapshotKeepsTheNewest(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "backups")
	vacuum := func(_ context.Context, p string) error {
		if _, err := os.Stat(p); err == nil {
			return errors.New("VACUUM INTO an existing file")
		}
		return os.WriteFile(p, []byte(filepath.Base(p)), 0o600)
	}
	base := time.Now().Add(-time.Hour)
	for i, v := range []string{"v1.0.0", "v1.1.0", "v1.1.0", "v1.2.0"} {
		p, err := Snapshot(ctx, vacuum, dir, v, SnapshotKeep)
		if err != nil || p != filepath.Join(dir, "icaro-"+v+".db") {
			t.Fatalf("%s: %q %v", v, p, err)
		}
		mod := base.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(p, mod, mod)
	}
	got, _ := filepath.Glob(filepath.Join(dir, "*.db"))
	if len(got) != 2 || filepath.Base(got[0]) != "icaro-v1.1.0.db" || filepath.Base(got[1]) != "icaro-v1.2.0.db" {
		t.Fatalf("kept %v", got)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("backups dir mode %v", fi.Mode())
	}
	if _, err := Snapshot(ctx, func(context.Context, string) error { return errors.New("disk full") }, dir, "v2", 2); err == nil {
		t.Fatal("vacuum error")
	}
	// A slash in a version stays in the file name's directory.
	p, err := Snapshot(ctx, vacuum, dir, "dev/x", 5)
	if err != nil || filepath.Dir(p) != dir {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := Snapshot(ctx, vacuum, filepath.Join(dir, "icaro-v1.2.0.db", "x"), "v3", 2); err == nil {
		t.Fatal("unwritable dir")
	}
}

func TestRestoreSnapshot(t *testing.T) {
	dir := t.TempDir()
	db, snap := filepath.Join(dir, "icaro.db"), filepath.Join(dir, "snap.db")
	for p, body := range map[string]string{db: "migrated", db + "-wal": "wal", db + "-shm": "shm", snap: "before"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RestoreSnapshot(snap, db); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(db); string(got) != "before" {
		t.Fatalf("db: %q", got)
	}
	for _, p := range []string{db + "-wal", db + "-shm", db + ".restore"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s left: %v", p, err)
		}
	}
	if err := RestoreSnapshot(filepath.Join(dir, "none.db"), db); err == nil {
		t.Fatal("missing snapshot")
	}
	if err := RestoreSnapshot(snap, filepath.Join(dir, "no", "icaro.db")); err == nil {
		t.Fatal("unwritable database dir")
	}
	// A WAL that cannot be removed (a directory with content) fails.
	if err := os.MkdirAll(filepath.Join(dir, "icaro.db-wal", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSnapshot(snap, db); err == nil {
		t.Fatal("WAL removal error")
	}
}
