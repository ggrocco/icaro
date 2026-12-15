package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// GitHubInstallation is a GitHub App installation the daemon heard about
// (ADR 0041).
type GitHubInstallation struct {
	ID                  int64
	Account             string
	TargetType          string
	RepositorySelection string
	Suspended           bool
	Removed             bool
	UpdatedAt           time.Time
}

const ghInstallCols = `id, account, target_type, repository_selection, suspended, removed, updated_at`

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PutGitHubInstallation records an installation's current state; empty
// text fields keep what was recorded before, since not every event
// carries them.
func (s *Store) PutGitHubInstallation(ctx context.Context, in *GitHubInstallation) error {
	_, err := s.exec(ctx, `INSERT INTO github_installations (`+ghInstallCols+`) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET
		account = CASE WHEN excluded.account = '' THEN github_installations.account ELSE excluded.account END,
		target_type = CASE WHEN excluded.target_type = '' THEN github_installations.target_type ELSE excluded.target_type END,
		repository_selection = CASE WHEN excluded.repository_selection = '' THEN github_installations.repository_selection ELSE excluded.repository_selection END,
		suspended = excluded.suspended, removed = excluded.removed, updated_at = excluded.updated_at`,
		in.ID, in.Account, in.TargetType, in.RepositorySelection, boolInt(in.Suspended), boolInt(in.Removed), ts(Now()))
	return err
}

// ListGitHubInstallations returns every recorded installation by id.
func (s *Store) ListGitHubInstallations(ctx context.Context) ([]*GitHubInstallation, error) {
	rows, err := s.query(ctx, `SELECT `+ghInstallCols+` FROM github_installations ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*GitHubInstallation
	for rows.Next() {
		var in GitHubInstallation
		var suspended, removed int
		var updated string
		if err := rows.Scan(&in.ID, &in.Account, &in.TargetType, &in.RepositorySelection, &suspended, &removed, &updated); err != nil {
			return nil, err
		}
		in.Suspended, in.Removed, in.UpdatedAt = suspended == 1, removed == 1, parseTS(updated)
		out = append(out, &in)
	}
	return out, rows.Err()
}

// GitHubApp is the GitHub App configured for one API host: public facts
// only, the credentials stay in the secret store (ADR 0041).
type GitHubApp struct {
	Host      string
	AppID     string
	Slug      string
	Owner     string
	HTMLURL   string
	UpdatedAt time.Time
}

const ghAppCols = `host, app_id, slug, owner, html_url, updated_at`

// PutGitHubApp records the App for its host, replacing what was there.
func (s *Store) PutGitHubApp(ctx context.Context, a *GitHubApp) error {
	_, err := s.exec(ctx, `INSERT INTO github_apps (`+ghAppCols+`) VALUES (?,?,?,?,?,?)
		ON CONFLICT (host) DO UPDATE SET app_id = excluded.app_id, slug = excluded.slug,
		owner = excluded.owner, html_url = excluded.html_url, updated_at = excluded.updated_at`,
		a.Host, a.AppID, a.Slug, a.Owner, a.HTMLURL, ts(Now()))
	return err
}

// GetGitHubApp returns the App recorded for host, or ErrNotFound.
func (s *Store) GetGitHubApp(ctx context.Context, host string) (*GitHubApp, error) {
	row := s.queryRow(ctx, `SELECT `+ghAppCols+` FROM github_apps WHERE host = ?`, host)
	var a GitHubApp
	var updated string
	if err := row.Scan(&a.Host, &a.AppID, &a.Slug, &a.Owner, &a.HTMLURL, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.UpdatedAt = parseTS(updated)
	return &a, nil
}
