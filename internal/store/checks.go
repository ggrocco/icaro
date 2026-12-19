package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Check states recorded in run_checks.state (ADR 0061); "" is a check
// that has not been accepted by the provider yet.
const (
	CheckQueued    = "queued"
	CheckRunning   = "running"
	CheckWaiting   = "waiting"
	CheckSucceeded = "succeeded"
	CheckFailed    = "failed"
	CheckCancelled = "cancelled"
	CheckSkipped   = "skipped"
)

// CheckDone reports whether a check state is final: nothing is sent after
// it.
func CheckDone(state string) bool {
	switch state {
	case CheckSucceeded, CheckFailed, CheckCancelled, CheckSkipped:
		return true
	}
	return false
}

// RunCheck is one commit check of a run (ADR 0061): the run's own, or a
// step's (StepID set).
type RunCheck struct {
	RunID       string
	Idx         int // the workflow checks block's entry
	StepID      string
	Integration string
	Reporter    string
	Name        string
	TargetJSON  string
	ExternalID  string
	// CheckID is the provider's id of the check, from the reporter's
	// create action; "" for providers without one.
	CheckID string
	// State is the last state the provider accepted.
	State string
	// OffReason, when set, is why the check reports nothing.
	OffReason string
	// Note says what the reporter chose, such as a fallback.
	Note string
	// URL is the check's page on the provider.
	URL          string
	Error        string
	FailingSince *time.Time
	Attempts     int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

const checkCols = `run_id, idx, step_id, integration, reporter, name, target_json, external_id, check_id, state, off_reason, note, url, error, failing_since, attempts, created_at, updated_at`

func scanCheck(sc interface{ Scan(...any) error }) (*RunCheck, error) {
	var c RunCheck
	var failing sql.NullString
	var created, updated string
	err := sc.Scan(&c.RunID, &c.Idx, &c.StepID, &c.Integration, &c.Reporter, &c.Name, &c.TargetJSON, &c.ExternalID, &c.CheckID,
		&c.State, &c.OffReason, &c.Note, &c.URL, &c.Error, &failing, &c.Attempts, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.FailingSince, c.CreatedAt, c.UpdatedAt = parseTSPtr(failing), parseTS(created), parseTS(updated)
	return &c, nil
}

func (s *Store) listChecks(ctx context.Context, where string, args ...any) ([]*RunCheck, error) {
	rows, err := s.query(ctx, `SELECT `+checkCols+` FROM run_checks WHERE `+where+` ORDER BY run_id, idx, step_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*RunCheck
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// EnsureRunChecks records a run's checks, keeping rows that exist, so a
// check's name and target stay as they were first rendered; it returns
// all the run's checks.
func (s *Store) EnsureRunChecks(ctx context.Context, runID string, checks []*RunCheck) ([]*RunCheck, error) {
	now := ts(Now())
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, c := range checks {
			if c.TargetJSON == "" {
				c.TargetJSON = "{}"
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO run_checks (run_id, idx, step_id, integration, reporter, name, target_json, external_id, off_reason, note, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (run_id, idx, step_id) DO NOTHING`),
				runID, c.Idx, c.StepID, c.Integration, c.Reporter, c.Name, c.TargetJSON, c.ExternalID, c.OffReason, c.Note, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ListRunChecks(ctx, runID)
}

// ListRunChecks returns a run's checks, the run's own before its steps'.
func (s *Store) ListRunChecks(ctx context.Context, runID string) ([]*RunCheck, error) {
	return s.listChecks(ctx, `run_id = ?`, runID)
}

// CheckSent records that the provider accepted state for a check, with
// its id and page when the reporter's action returned them, and clears
// the last error.
func (s *Store) CheckSent(ctx context.Context, runID string, idx int, stepID, state, checkID, url string) error {
	res, err := s.exec(ctx, `UPDATE run_checks SET state = ?, check_id = CASE WHEN ? = '' THEN check_id ELSE ? END,
		url = CASE WHEN ? = '' THEN url ELSE ? END,
		error = '', failing_since = NULL, attempts = 0, updated_at = ? WHERE run_id = ? AND idx = ? AND step_id = ?`,
		state, checkID, checkID, url, url, ts(Now()), runID, idx, stepID)
	if err != nil {
		return err
	}
	return affected(res)
}

// CheckFailed records a failed report: the error, when the check started
// failing, and one more attempt.
func (s *Store) CheckFailed(ctx context.Context, runID string, idx int, stepID, msg string) error {
	now := ts(Now())
	res, err := s.exec(ctx, `UPDATE run_checks SET error = ?, failing_since = COALESCE(failing_since, ?), attempts = attempts + 1, updated_at = ?
		WHERE run_id = ? AND idx = ? AND step_id = ?`, msg, now, now, runID, idx, stepID)
	if err != nil {
		return err
	}
	return affected(res)
}

// OpenCheckRuns lists the runs with a check that still has something to
// send: not off, and not in a final state.
func (s *Store) OpenCheckRuns(ctx context.Context) ([]string, error) {
	rows, err := s.query(ctx, `SELECT DISTINCT run_id FROM run_checks WHERE off_reason = '' AND state NOT IN (?, ?, ?, ?) ORDER BY run_id`,
		CheckSucceeded, CheckFailed, CheckCancelled, CheckSkipped)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// FailingChecks returns the checks whose reports have failed since
// before t, for the doctor.
func (s *Store) FailingChecks(ctx context.Context, before time.Time) ([]*RunCheck, error) {
	return s.listChecks(ctx, `failing_since IS NOT NULL AND failing_since < ?`, ts(before))
}

// RunChecksForCommit returns the run-level checks of an integration whose
// recorded target's sha is the given one. sha must be a hex commit id. The
// query narrows by substring; the decoded target decides.
func (s *Store) RunChecksForCommit(ctx context.Context, integration, sha string) ([]*RunCheck, error) {
	if !hexID(sha) {
		return nil, fmt.Errorf("commit %q is not a hex id", sha)
	}
	all, err := s.listChecks(ctx, `integration = ? AND step_id = '' AND target_json LIKE ?`, integration, "%"+sha+"%")
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, c := range all {
		var t map[string]any
		if json.Unmarshal([]byte(c.TargetJSON), &t) == nil && t["sha"] == sha {
			out = append(out, c)
		}
	}
	return out, nil
}

func hexID(s string) bool {
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
