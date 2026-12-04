package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// VaultEntryRow is a sealed vault entry (ADR 0048). FieldsCT is the sealed
// JSON object of the entry's fields; FieldNames lists their names, which
// are not secret, so listings never need the key.
type VaultEntryRow struct {
	Name       string
	Kind       string
	URL        string
	FieldsCT   []byte
	FieldNames []string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	CreatedBy  string
}

// VaultGrantRow lets the sessions of Profile read Entry, in Project only
// when it is set.
type VaultGrantRow struct {
	Entry     string
	Profile   string
	Project   string
	CreatedAt time.Time
	CreatedBy string
}

// VaultAuditRow is one append-only audit record. It never holds a value.
type VaultAuditRow struct {
	ID        string
	At        time.Time
	Action    string
	Entry     string
	Field     string
	Principal string
	SessionID string
	Profile   string
	Project   string
	Outcome   string
	Reason    string
}

// VaultAuditFilter narrows ListVaultAudit. Zero fields match everything;
// Limit defaults to 100 and is capped at 1000.
type VaultAuditFilter struct {
	Entry     string
	SessionID string
	Action    string
	Since     time.Time
	Limit     int
}

const vaultEntryCols = `name, kind, url, fields_ct, field_names_json, created_at, updated_at, created_by`

// PutVaultEntry inserts or replaces an entry. Replacing keeps created_at,
// created_by and the entry's grants.
func (s *Store) PutVaultEntry(ctx context.Context, r *VaultEntryRow) error {
	names, _ := json.Marshal(orEmpty(r.FieldNames)) // a []string always encodes
	now := ts(Now())
	_, err := s.exec(ctx, `INSERT INTO vault_entries (`+vaultEntryCols+`) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT (name) DO UPDATE SET kind = excluded.kind, url = excluded.url, fields_ct = excluded.fields_ct,
		field_names_json = excluded.field_names_json, updated_at = excluded.updated_at`,
		r.Name, r.Kind, r.URL, r.FieldsCT, string(names), now, now, r.CreatedBy)
	return err
}

// GetVaultEntry fetches one entry.
func (s *Store) GetVaultEntry(ctx context.Context, name string) (*VaultEntryRow, error) {
	r, err := scanVaultEntry(s.queryRow(ctx, `SELECT `+vaultEntryCols+` FROM vault_entries WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// ListVaultEntries returns every entry ordered by name (fields sealed).
func (s *Store) ListVaultEntries(ctx context.Context) ([]*VaultEntryRow, error) {
	rows, err := s.query(ctx, `SELECT `+vaultEntryCols+` FROM vault_entries ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*VaultEntryRow
	for rows.Next() {
		r, err := scanVaultEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteVaultEntry removes an entry and, by cascade, its grants. Its audit
// rows stay.
func (s *Store) DeleteVaultEntry(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		// Delete grants explicitly too: a Postgres or SQLite build without
		// foreign keys enforced must not leave grants that a new entry of
		// the same name would inherit.
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM vault_grants WHERE entry = ?`), name); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM vault_entries WHERE name = ?`), name)
		if err != nil {
			return err
		}
		return affected(res)
	})
}

func scanVaultEntry(sc interface{ Scan(...any) error }) (*VaultEntryRow, error) {
	var r VaultEntryRow
	var names, created, updated string
	if err := sc.Scan(&r.Name, &r.Kind, &r.URL, &r.FieldsCT, &names, &created, &updated, &r.CreatedBy); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(names), &r.FieldNames)
	r.CreatedAt, r.UpdatedAt = parseTS(created), parseTS(updated)
	return &r, nil
}

// PutVaultGrant adds a grant; adding one that exists is a no-op. The entry
// must exist.
func (s *Store) PutVaultGrant(ctx context.Context, g *VaultGrantRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM vault_entries WHERE name = ?`), g.Entry).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO vault_grants (entry, profile, project, created_at, created_by) VALUES (?,?,?,?,?)
			ON CONFLICT (entry, profile, project) DO NOTHING`), g.Entry, g.Profile, g.Project, ts(Now()), g.CreatedBy)
		return err
	})
}

// DeleteVaultGrant removes one grant.
func (s *Store) DeleteVaultGrant(ctx context.Context, entry, profile, project string) error {
	res, err := s.exec(ctx, `DELETE FROM vault_grants WHERE entry = ? AND profile = ? AND project = ?`, entry, profile, project)
	if err != nil {
		return err
	}
	return affected(res)
}

// ListVaultGrants returns the grants of one entry, or of every entry when
// entry is empty, ordered by entry, profile and project.
func (s *Store) ListVaultGrants(ctx context.Context, entry string) ([]*VaultGrantRow, error) {
	q := `SELECT entry, profile, project, created_at, created_by FROM vault_grants`
	var args []any
	if entry != "" {
		q += ` WHERE entry = ?`
		args = append(args, entry)
	}
	rows, err := s.query(ctx, q+` ORDER BY entry, profile, project`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*VaultGrantRow
	for rows.Next() {
		var g VaultGrantRow
		var created string
		if err := rows.Scan(&g.Entry, &g.Profile, &g.Project, &created, &g.CreatedBy); err != nil {
			return nil, err
		}
		g.CreatedAt = parseTS(created)
		out = append(out, &g)
	}
	return out, rows.Err()
}

// AppendVaultAudit writes one audit row. ID and At are filled in when
// empty.
func (s *Store) AppendVaultAudit(ctx context.Context, r *VaultAuditRow) error {
	if r.ID == "" {
		r.ID = NewID()
	}
	if r.At.IsZero() {
		r.At = Now()
	}
	_, err := s.exec(ctx, `INSERT INTO vault_audit (id, at, action, entry, field, principal, session_id, profile, project, outcome, reason)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, ts(r.At), r.Action, r.Entry, r.Field, r.Principal, r.SessionID, r.Profile, r.Project, r.Outcome, r.Reason)
	return err
}

// ListVaultAudit returns audit rows, newest first.
func (s *Store) ListVaultAudit(ctx context.Context, f VaultAuditFilter) ([]*VaultAuditRow, error) {
	var where []string
	var args []any
	for _, c := range []struct{ col, v string }{{"entry", f.Entry}, {"session_id", f.SessionID}, {"action", f.Action}} {
		if c.v != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	if !f.Since.IsZero() {
		where = append(where, "at >= ?")
		args = append(args, ts(f.Since))
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := `SELECT id, at, action, entry, field, principal, session_id, profile, project, outcome, reason FROM vault_audit`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*VaultAuditRow
	for rows.Next() {
		var r VaultAuditRow
		var at string
		if err := rows.Scan(&r.ID, &at, &r.Action, &r.Entry, &r.Field, &r.Principal, &r.SessionID, &r.Profile, &r.Project, &r.Outcome, &r.Reason); err != nil {
			return nil, err
		}
		r.At = parseTS(at)
		out = append(out, &r)
	}
	return out, rows.Err()
}

// PruneVaultAudit deletes audit rows older than before, the only deletion
// the audit trail allows. It returns how many went.
func (s *Store) PruneVaultAudit(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.exec(ctx, `DELETE FROM vault_audit WHERE at < ?`, ts(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
