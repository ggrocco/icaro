package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// watchRig fakes the machine around Watch: a clock that each wait moves
// on, the daemon lock, the daemon's health and what was done.
type watchRig struct {
	now                        time.Time
	locked                     []bool // successive answers; the last repeats
	lockErr                    error
	health                     func(started int) (string, error)
	startErr, stopErr, rollErr error
	started                    int
	did                        []string
}

func (r *watchRig) config(t *testing.T) WatchConfig {
	dir := t.TempDir()
	db := filepath.Join(dir, "icaro.db")
	snap := filepath.Join(dir, "snap.db")
	_ = os.WriteFile(db, []byte("migrated"), 0o600)
	_ = os.WriteFile(snap, []byte("before"), 0o600)
	return WatchConfig{
		Exe: filepath.Join(dir, "icaro"), From: "v1.0.0", To: "v1.1.0", Snapshot: snap, DB: db, RunDir: dir,
		Locked: func() (bool, error) {
			l := r.locked[0]
			if len(r.locked) > 1 {
				r.locked = r.locked[1:]
			}
			return l, r.lockErr
		},
		Start: func(context.Context) error {
			r.started++
			r.did = append(r.did, "start")
			return r.startErr
		},
		Stop:     func(context.Context) error { r.did = append(r.did, "stop"); return r.stopErr },
		Health:   func(context.Context) (string, error) { return r.health(r.started) },
		Rollback: func() error { r.did = append(r.did, "rollback"); return r.rollErr },
		Now:      func() time.Time { return r.now },
		After: func(d time.Duration) <-chan time.Time {
			r.now = r.now.Add(d)
			ch := make(chan time.Time, 1)
			ch <- r.now
			return ch
		},
	}
}

func (r *watchRig) marker(t *testing.T, cfg WatchConfig) *HandoffRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cfg.RunDir, RollbackMarker))
	if err != nil {
		return nil
	}
	rec := &HandoffRecord{}
	if err := json.Unmarshal(b, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestWatchHandsOff(t *testing.T) {
	r := &watchRig{now: t0, locked: []bool{true, true, false}, health: func(int) (string, error) { return "1.1.0", nil }}
	cfg := r.config(t)
	if err := Watch(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.did, ",") != "start" || r.marker(t, cfg) != nil {
		t.Fatalf("did %v", r.did)
	}
	if got, _ := os.ReadFile(cfg.DB); string(got) != "migrated" {
		t.Fatal("a good handoff keeps the database")
	}
}

func TestWatchWaitsForTheNewVersion(t *testing.T) {
	answers := 0
	r := &watchRig{now: t0, locked: []bool{false}, health: func(int) (string, error) {
		answers++
		if answers < 3 {
			return "", errors.New("connection refused")
		}
		return "v1.1.0", nil
	}}
	if err := Watch(context.Background(), r.config(t)); err != nil || answers != 3 {
		t.Fatalf("%v after %d answers", err, answers)
	}
}

func TestWatchRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rig    watchRig
		reason string
		did    string
		dbWant string
	}{
		{name: "wrong version", rig: watchRig{locked: []bool{false}, health: func(int) (string, error) { return "v1.0.0", nil }},
			reason: "reports version v1.0.0, not v1.1.0", did: "start,stop,rollback,start", dbWant: "before"},
		{name: "no answer", rig: watchRig{locked: []bool{false}, health: func(int) (string, error) { return "", errors.New("refused") }},
			reason: "did not answer within 1m0s (last error: refused)", did: "start,stop,rollback,start", dbWant: "before"},
		{name: "does not start", rig: watchRig{locked: []bool{false}, startErr: errors.New("exit 1"), health: func(int) (string, error) { return "", nil }},
			reason: "did not start: exit 1", did: "start,stop,rollback,start", dbWant: "before"},
		{name: "old daemon stays", rig: watchRig{locked: []bool{true}, health: func(int) (string, error) { return "", nil }},
			reason: "the old daemon did not stop", did: "rollback", dbWant: "migrated"},
		// Regression: an old daemon slower than the timeout exits 0
		// after the rollback, which no service manager restarts, so the
		// watcher starts it again once it lets go of the lock.
		{name: "old daemon slow", rig: watchRig{locked: append(slices.Repeat([]bool{true}, 400), false), health: func(int) (string, error) { return "", nil }},
			reason: "the old daemon did not stop", did: "rollback,start", dbWant: "migrated"},
		{name: "lock unreadable", rig: watchRig{locked: []bool{false}, lockErr: errors.New("EIO"), health: func(int) (string, error) { return "", nil }},
			reason: "cannot read the daemon lock: EIO", did: "rollback", dbWant: "migrated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rig
			r.now = t0
			cfg := r.config(t)
			cfg.Timeout = time.Minute
			err := Watch(context.Background(), cfg)
			if !errors.Is(err, ErrRolledBack) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("%v", err)
			}
			if strings.Join(r.did, ",") != tc.did {
				t.Fatalf("did %v", r.did)
			}
			if got, _ := os.ReadFile(cfg.DB); string(got) != tc.dbWant {
				t.Fatalf("db %q", got)
			}
			m := r.marker(t, cfg)
			if m == nil || m.To != "v1.1.0" || m.From != "v1.0.0" || !strings.Contains(m.Error, tc.reason) {
				t.Fatalf("marker %+v", m)
			}
		})
	}
}

func TestWatchRollbackReportsEveryFailure(t *testing.T) {
	r := &watchRig{now: t0, locked: []bool{false}, startErr: errors.New("exit 1"), stopErr: errors.New("stop failed"),
		rollErr: errors.New("no prev"), health: func(int) (string, error) { return "", nil }}
	cfg := r.config(t)
	cfg.Snapshot = filepath.Join(cfg.RunDir, "missing.db")
	cfg.RunDir = filepath.Join(cfg.RunDir, "gone", "deeper")
	err := Watch(context.Background(), cfg)
	for _, want := range []string{"stop failed", "no prev", "restore the database snapshot", "record the rollback", "start the previous daemon"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
}

// An old daemon that never stops is left running and not started again;
// one that stops after the rollback is started, and a start that fails
// or a cancelled wait is reported.
func TestWatchSlowStop(t *testing.T) {
	stays := &watchRig{now: t0, locked: []bool{true}, health: func(int) (string, error) { return "", nil }}
	if err := Watch(context.Background(), stays.config(t)); !strings.Contains(fmt.Sprint(err), "still holds the lock after 6m0s") || stays.started != 0 {
		t.Fatalf("%v, %d starts", err, stays.started)
	}
	slow := &watchRig{now: t0, locked: append(slices.Repeat([]bool{true}, 300), false), startErr: errors.New("exit 1"), health: func(int) (string, error) { return "", nil }}
	if err := Watch(context.Background(), slow.config(t)); !errors.Is(err, ErrRolledBack) || !strings.Contains(err.Error(), "start the previous daemon: exit 1") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := &watchRig{now: t0, locked: []bool{true}, health: func(int) (string, error) { return "", nil }}
	cfg := cancelled.config(t)
	after := cfg.After
	cfg.After = func(d time.Duration) <-chan time.Time {
		if cancelled.now.After(t0.Add(HandoffTimeout)) {
			cancel()
			return make(chan time.Time)
		}
		return after(d)
	}
	if err := Watch(ctx, cfg); !errors.Is(err, ErrRolledBack) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestWatchDefaultsAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := WatchConfig{Exe: filepath.Join(t.TempDir(), "icaro"), Locked: func() (bool, error) { return true, nil }}
	if err := Watch(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting for the lock: %v", err)
	}
	cfg = WatchConfig{
		Exe:    filepath.Join(t.TempDir(), "icaro"),
		Locked: func() (bool, error) { return false, nil },
		Start:  func(context.Context) error { return nil },
		Health: func(context.Context) (string, error) { return "", errors.New("refused") },
	}
	if err := Watch(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting for health: %v", err)
	}
	// The default rollback restores Exe from its .prev.
	exe := filepath.Join(t.TempDir(), "icaro")
	_ = os.WriteFile(exe, []byte("new"), 0o600)
	_ = os.WriteFile(PrevPath(exe), []byte("old"), 0o600)
	cfg = WatchConfig{
		Exe: exe, RunDir: t.TempDir(), Timeout: time.Millisecond, Interval: time.Millisecond,
		Locked: func() (bool, error) { return false, nil },
		Start:  func(context.Context) error { return nil },
		Stop:   func(context.Context) error { return nil },
		Health: func(context.Context) (string, error) { return "v0", nil },
		To:     "v1",
	}
	if err := Watch(context.Background(), cfg); !errors.Is(err, ErrRolledBack) {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old" {
		t.Fatalf("default rollback: %q", got)
	}
}

func TestSameVersion(t *testing.T) {
	if !SameVersion("v1.2.3", "1.2.3") || SameVersion("v1.2.3", "v1.2.4") {
		t.Fatal("SameVersion")
	}
}
