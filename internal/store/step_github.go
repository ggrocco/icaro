package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// StepGitHubGrant is one attempt's GitHub step access (ADR 0041).
type StepGitHubGrant struct {
	ID           string
	RunID        string
	StepID       string
	Attempt      int
	Profile      string
	TokenHash    string
	Repositories []string
	Permissions  map[string]string
	// Installation is the trigger's installation id, 0 to look it up.
	Installation int64
	CreatedAt    time.Time
}

// StepGitHubToken is an installation token minted for a grant, sealed
// with the daemon's master key.
type StepGitHubToken struct {
	GrantID    string
	Repository string
	Sealed     string
	ExpiresAt  time.Time
}

// PutStepGitHubGrant records a grant.
func (s *Store) PutStepGitHubGrant(ctx context.Context, g *StepGitHubGrant) error {
	// Neither a string list nor a string map can fail to marshal.
	repos, _ := json.Marshal(g.Repositories)
	perms, _ := json.Marshal(g.Permissions)
	_, err := s.exec(ctx, `INSERT INTO step_github_grants (id, run_id, step_id, attempt, profile, token_hash, repositories, permissions, installation, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.RunID, g.StepID, g.Attempt, g.Profile, g.TokenHash, string(repos), string(perms), g.Installation, ts(Now()))
	return err
}

const grantColumns = `id, run_id, step_id, attempt, profile, token_hash, repositories, permissions, installation, created_at`

func scanGrant(sc interface{ Scan(...any) error }) (*StepGitHubGrant, error) {
	var g StepGitHubGrant
	var repos, perms, created string
	if err := sc.Scan(&g.ID, &g.RunID, &g.StepID, &g.Attempt, &g.Profile, &g.TokenHash, &repos, &perms, &g.Installation, &created); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(repos), &g.Repositories); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(perms), &g.Permissions); err != nil {
		return nil, err
	}
	g.CreatedAt = parseTS(created)
	return &g, nil
}

// GetStepGitHubGrant returns a grant, or ErrNotFound.
func (s *Store) GetStepGitHubGrant(ctx context.Context, id string) (*StepGitHubGrant, error) {
	g, err := scanGrant(s.queryRow(ctx, `SELECT `+grantColumns+` FROM step_github_grants WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return g, err
}

// ListStepGitHubGrants returns every grant, oldest first; with runID set,
// only that run's.
func (s *Store) ListStepGitHubGrants(ctx context.Context, runID string) ([]*StepGitHubGrant, error) {
	q, args := `SELECT `+grantColumns+` FROM step_github_grants`, []any{}
	if runID != "" {
		q, args = q+` WHERE run_id = ?`, append(args, runID)
	}
	rows, err := s.query(ctx, q+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*StepGitHubGrant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// DeleteStepGitHubGrant forgets a grant and its sealed tokens; a missing
// one is not an error.
func (s *Store) DeleteStepGitHubGrant(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM step_github_tokens WHERE grant_id = ?`), id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM step_github_grants WHERE id = ?`), id)
		return err
	})
}

// PutStepGitHubToken records a sealed token for a grant's repository,
// replacing an earlier one.
func (s *Store) PutStepGitHubToken(ctx context.Context, t *StepGitHubToken) error {
	_, err := s.exec(ctx, `INSERT INTO step_github_tokens (grant_id, repository, sealed, expires_at) VALUES (?,?,?,?)
		ON CONFLICT (grant_id, repository) DO UPDATE SET sealed = excluded.sealed, expires_at = excluded.expires_at`,
		t.GrantID, t.Repository, t.Sealed, ts(t.ExpiresAt))
	return err
}

// StepGitHubTokens returns a grant's sealed tokens.
func (s *Store) StepGitHubTokens(ctx context.Context, grantID string) ([]*StepGitHubToken, error) {
	rows, err := s.query(ctx, `SELECT grant_id, repository, sealed, expires_at FROM step_github_tokens WHERE grant_id = ? ORDER BY repository`, grantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*StepGitHubToken
	for rows.Next() {
		var t StepGitHubToken
		var exp string
		if err := rows.Scan(&t.GrantID, &t.Repository, &t.Sealed, &exp); err != nil {
			return nil, err
		}
		t.ExpiresAt = parseTS(exp)
		out = append(out, &t)
	}
	return out, rows.Err()
}

// InsertStepGitHubToken records a sealed token for a grant's repository
// unless one is already there; false means another request won.
func (s *Store) InsertStepGitHubToken(ctx context.Context, t *StepGitHubToken) (bool, error) {
	res, err := s.exec(ctx, `INSERT INTO step_github_tokens (grant_id, repository, sealed, expires_at) VALUES (?,?,?,?)
		ON CONFLICT (grant_id, repository) DO NOTHING`,
		t.GrantID, t.Repository, t.Sealed, ts(t.ExpiresAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteStepGitHubToken removes a grant's token for repository if it is
// still the one sealed; false means another request replaced it first.
func (s *Store) DeleteStepGitHubToken(ctx context.Context, grantID, repository, sealed string) (bool, error) {
	res, err := s.exec(ctx, `DELETE FROM step_github_tokens WHERE grant_id = ? AND repository = ? AND sealed = ?`, grantID, repository, sealed)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
