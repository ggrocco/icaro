package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// HandoffActive is the update_state.handoff value while a daemon hands
// off to a new binary; "" when none does (ADR 0060).
const HandoffActive = "handing_off"

// RollbackMarker is the file, in the run directory, where the watcher
// records a rollback for the old daemon to read at startup. It does not
// depend on the database, which the rollback may have restored.
const RollbackMarker = "update-rolled-back"

// HandoffRecord describes one handoff: update_state.pending while it
// runs, and the rollback marker's content after a rollback.
type HandoffRecord struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	Snapshot string    `json:"snapshot,omitempty"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// HandoffStore persists the handoff in the update_state row, moved by
// compare-and-set.
type HandoffStore interface {
	LoadHandoff(ctx context.Context) (state, record string, err error)
	// MoveHandoff sets the handoff to `to` with record if it is `from`,
	// else returns an error.
	MoveHandoff(ctx context.Context, from, to, record string) error
}

// HandoffConfig is what Handoff needs.
type HandoffConfig struct {
	Store HandoffStore
	// Snapshot copies the database before the swap and returns the
	// copy's path, "" when the database cannot be snapshotted
	// (Postgres).
	Snapshot func(ctx context.Context, from string) (string, error)
	// Check, when set, runs after the snapshot and right before the
	// swap; an error undoes the handoff. The installer passes the quiet
	// check, so work that started while the snapshot ran keeps the old
	// daemon alive.
	Check    func(ctx context.Context) error
	Swap     func() error
	Rollback func() error
	// Spawn starts the watcher (`icaro update --watch-handoff`) from the
	// previous binary, detached from the daemon.
	Spawn func(rec HandoffRecord) error
	Now   func() time.Time
}

// Handoff records the handoff, snapshots the database, swaps the staged
// binary in and starts the watcher. Every failure before the watcher
// runs undoes what it did, and the old daemon keeps running.
func Handoff(ctx context.Context, cfg HandoffConfig, from, to string) error {
	rec := HandoffRecord{From: from, To: to, At: cfg.Now()}
	b, _ := json.Marshal(rec)
	if err := cfg.Store.MoveHandoff(ctx, "", HandoffActive, string(b)); err != nil {
		return fmt.Errorf("record the handoff: %w", err)
	}
	undo := func(err error) error {
		if uerr := cfg.Store.MoveHandoff(context.WithoutCancel(ctx), HandoffActive, "", ""); uerr != nil {
			err = errors.Join(err, uerr)
		}
		return err
	}
	snap, err := cfg.Snapshot(ctx, from)
	if err != nil {
		return undo(fmt.Errorf("snapshot the database: %w", err))
	}
	rec.Snapshot = snap
	if cfg.Check != nil {
		if err := cfg.Check(ctx); err != nil {
			return undo(err)
		}
	}
	if err := cfg.Swap(); err != nil {
		return undo(err)
	}
	if err := cfg.Spawn(rec); err != nil {
		if rerr := cfg.Rollback(); rerr != nil {
			err = errors.Join(err, fmt.Errorf("restore the previous binary: %w", rerr))
		}
		return undo(fmt.Errorf("start the handoff watcher: %w", err))
	}
	return nil
}

// Reconcile settles a handoff at daemon startup: it records whether the
// last install came up (this daemon runs its version) or was rolled
// back (the watcher left a marker, or this daemon runs another
// version), marks a rolled-back version failed, and clears the handoff.
func Reconcile(ctx context.Context, m *Monitor, hs HandoffStore, runDir string, now time.Time) error {
	markerPath := filepath.Join(runDir, RollbackMarker)
	var marker *HandoffRecord
	if b, err := os.ReadFile(markerPath); err == nil { //nolint:gosec // our run dir
		var r HandoffRecord
		if json.Unmarshal(b, &r) == nil && r.To != "" {
			marker = &r
		}
	}
	state, raw, err := hs.LoadHandoff(ctx)
	if err != nil {
		return err
	}
	var rec HandoffRecord
	if state == HandoffActive {
		_ = json.Unmarshal([]byte(raw), &rec)
	}
	current := m.cfg.Current
	switch {
	case marker != nil:
		rec = *marker
		if rec.Error == "" {
			rec.Error = "the new daemon did not come up"
		}
		fallthrough
	case state == HandoffActive && rec.To != "" && !SameVersion(rec.To, current):
		if rec.Error == "" {
			rec.Error = "the daemon came back on " + current + ", not " + rec.To
		}
		_, err = m.Edit(ctx, func(s *State) {
			s.Failed = rec.To
			s.Pending, s.PendingSince, s.Waiting = "", time.Time{}, ""
			s.LastInstall = InstallRecord{Version: rec.To, From: rec.From, Outcome: OutcomeRolledBack, Error: rec.Error, At: now}
		})
	case state == HandoffActive && rec.To != "":
		_, err = m.Edit(ctx, func(s *State) {
			s.Pending, s.PendingSince, s.Waiting = "", time.Time{}, ""
			s.LastInstall = InstallRecord{Version: rec.To, From: rec.From, Outcome: OutcomeInstalled, At: now}
		})
	}
	if err != nil {
		return err
	}
	if marker != nil {
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if state == HandoffActive {
		return hs.MoveHandoff(ctx, HandoffActive, "", "")
	}
	return nil
}

// WriteRollbackMarker records a rollback for the old daemon to read.
func WriteRollbackMarker(runDir string, rec HandoffRecord) error {
	b, _ := json.Marshal(rec)
	return os.WriteFile(filepath.Join(runDir, RollbackMarker), b, 0o600)
}

// SnapshotKeep is how many database snapshots are kept.
const SnapshotKeep = 2

// Snapshot writes the database to dir/icaro-<version>.db with vacuum
// (SQLite VACUUM INTO, a consistent copy of a live database) and keeps
// only the newest keep snapshots.
func Snapshot(ctx context.Context, vacuum func(ctx context.Context, path string) error, dir, version string, keep int) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := "icaro-" + strings.NewReplacer("/", "_", string(filepath.Separator), "_").Replace(version) + ".db"
	p := filepath.Join(dir, name)
	// VACUUM INTO refuses an existing file.
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := vacuum(ctx, p); err != nil {
		return "", err
	}
	return p, pruneSnapshots(dir, keep)
}

func pruneSnapshots(dir string, keep int) error {
	matches, err := filepath.Glob(filepath.Join(dir, "icaro-*.db"))
	if err != nil {
		return err
	}
	type snap struct {
		path string
		mod  time.Time
	}
	var snaps []snap
	for _, p := range matches {
		if fi, err := os.Stat(p); err == nil {
			snaps = append(snaps, snap{p, fi.ModTime()})
		}
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].mod.After(snaps[j].mod) })
	for i := keep; i < len(snaps); i++ {
		if err := os.Remove(snaps[i].path); err != nil {
			return err
		}
	}
	return nil
}

// RestoreSnapshot puts a snapshot back as the database at db. No daemon
// may hold it open: the copy replaces the file and drops its WAL.
func RestoreSnapshot(snapshot, db string) error {
	src, err := os.Open(snapshot) //nolint:gosec // a path we wrote
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	tmp := db + ".restore"
	dst, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // the configured database
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(db + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Rename(tmp, db)
}
