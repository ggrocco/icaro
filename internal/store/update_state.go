package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrHandoffMoved is returned when an update handoff is no longer at the
// step a writer expected.
var ErrHandoffMoved = errors.New("update handoff moved")

// UpdateStateRow is the daemon's one row of automatic-update state
// (ADR 0060). State and Pending are JSON owned by internal/update.
type UpdateStateRow struct {
	State     string
	Handoff   string
	Pending   string
	UpdatedAt time.Time
}

// GetUpdateState reads the row; with none yet it returns an empty row.
func (s *Store) GetUpdateState(ctx context.Context) (*UpdateStateRow, error) {
	var r UpdateStateRow
	var updated string
	err := s.queryRow(ctx, `SELECT state, handoff, pending, updated_at FROM update_state WHERE id = 1`).
		Scan(&r.State, &r.Handoff, &r.Pending, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return &UpdateStateRow{State: "{}"}, nil
	}
	if err != nil {
		return nil, err
	}
	r.UpdatedAt = parseTS(updated)
	return &r, nil
}

// PutUpdateState writes the check state, leaving the handoff as it is.
func (s *Store) PutUpdateState(ctx context.Context, state string) error {
	_, err := s.exec(ctx, `INSERT INTO update_state (id, state, updated_at) VALUES (1, ?, ?)
		ON CONFLICT (id) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`, state, ts(Now()))
	return err
}

// MoveUpdateHandoff moves the handoff from one step to another and sets
// its pending JSON, only if it is still at from. It returns
// ErrHandoffMoved when another writer moved it first.
func (s *Store) MoveUpdateHandoff(ctx context.Context, from, to, pending string) error {
	now := ts(Now())
	if _, err := s.exec(ctx, `INSERT INTO update_state (id, updated_at) VALUES (1, ?) ON CONFLICT (id) DO NOTHING`, now); err != nil {
		return err
	}
	res, err := s.exec(ctx, `UPDATE update_state SET handoff = ?, pending = ?, updated_at = ? WHERE id = 1 AND handoff = ?`, to, pending, now, from)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrHandoffMoved
	}
	return nil
}

// UpdateBusy counts the work an automatic update waits for (ADR 0060):
// what a daemon restart would cut rather than re-attach.
type UpdateBusy struct {
	ChatTurns  int // assistant turns queued or running
	BotTurns   int // bot turns starting or running
	AgentSteps int // agent steps running
	YoungSteps int // other steps that started after the cut-off
}

// UpdateBusy counts in-flight work; steps that started at or after
// youngSince count as young.
func (s *Store) UpdateBusy(ctx context.Context, youngSince time.Time) (UpdateBusy, error) {
	var b UpdateBusy
	err := s.queryRow(ctx, `SELECT
		(SELECT COUNT(*) FROM chat_messages WHERE status IN (?, ?)),
		(SELECT COUNT(*) FROM bot_deliveries WHERE status IN (?, ?)),
		(SELECT COUNT(*) FROM step_runs WHERE status = ? AND kind = 'agent'),
		(SELECT COUNT(*) FROM step_runs WHERE status = ? AND kind <> 'agent' AND started_at IS NOT NULL AND started_at >= ?)`,
		TurnQueued, TurnRunning, DeliveryStarting, DeliveryRunning, StepRunning, StepRunning, ts(youngSince)).
		Scan(&b.ChatTurns, &b.BotTurns, &b.AgentSteps, &b.YoungSteps)
	return b, err
}

// ErrNoSnapshot is returned by VacuumInto on a database that cannot be
// copied to a file (Postgres).
var ErrNoSnapshot = errors.New("only a SQLite database can be snapshotted")

// VacuumInto writes a consistent copy of a live SQLite database to path,
// which must not exist.
func (s *Store) VacuumInto(ctx context.Context, path string) error {
	if s.dialect != SQLite {
		return ErrNoSnapshot
	}
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}
