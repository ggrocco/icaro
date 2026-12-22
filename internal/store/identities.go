package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// IdentityRow links an account to an identity at an OpenID provider (ADR
// 0063). Subject is empty until the first sign-in binds it.
type IdentityRow struct {
	ID         string
	UserID     string
	Provider   string
	Email      string // lowercased
	Subject    string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

const identityCols = `id, user_id, provider, email, subject, created_at, last_used_at`

func scanIdentity(sc interface{ Scan(...any) error }) (*IdentityRow, error) {
	var r IdentityRow
	var sub, last sql.NullString
	var created string
	err := sc.Scan(&r.ID, &r.UserID, &r.Provider, &r.Email, &sub, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Subject, r.CreatedAt, r.LastUsedAt = sub.String, parseTS(created), parseTSPtr(last)
	return &r, nil
}

// LinkIdentity stores a link. A user already linked to the provider, or
// an email already linked to another user there, is ErrConflict.
func (s *Store) LinkIdentity(ctx context.Context, r *IdentityRow) error {
	r.CreatedAt = Now()
	_, err := s.exec(ctx, `INSERT INTO user_identities (`+identityCols+`) VALUES (?,?,?,?,?,?,?)`,
		r.ID, r.UserID, r.Provider, r.Email, nullStr(r.Subject), ts(r.CreatedAt), nil)
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// UnlinkIdentity removes a user's link to a provider and ends the
// sessions it opened.
func (s *Store) UnlinkIdentity(ctx context.Context, userID, provider string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_identities WHERE user_id = ? AND provider = ?`), userID, provider)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM ui_sessions WHERE user_id = ? AND method LIKE ?`), userID, "oidc:"+provider+"%")
		return err
	})
}

// ListIdentities returns a user's links, by provider.
func (s *Store) ListIdentities(ctx context.Context, userID string) ([]IdentityRow, error) {
	rows, err := s.query(ctx, `SELECT `+identityCols+` FROM user_identities WHERE user_id = ? ORDER BY provider`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []IdentityRow
	for rows.Next() {
		r, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// FindIdentity returns the link a sign-in at provider matches: the one
// bound to subject, else, when email is set, the unbound one with that
// email.
func (s *Store) FindIdentity(ctx context.Context, provider, subject, email string) (*IdentityRow, error) {
	r, err := scanIdentity(s.queryRow(ctx, `SELECT `+identityCols+` FROM user_identities WHERE provider = ? AND subject = ?`, provider, subject))
	if !errors.Is(err, ErrNotFound) || email == "" {
		return r, err
	}
	return scanIdentity(s.queryRow(ctx, `SELECT `+identityCols+` FROM user_identities WHERE provider = ? AND email = ? AND subject IS NULL`, provider, email))
}

// PasskeyUse is a passkey assertion to record by compare-and-set on its
// sign count.
type PasskeyUse struct {
	ID          string
	OldCount    int64
	NewCount    int64
	BackupState bool
}

// IdentitySignIn binds subject to the link if it has none, records its
// use, records the step-up passkey's use when step is set, and opens the
// session, in one transaction. A link bound meanwhile to another subject,
// or gone, or a passkey used concurrently, is ErrConflict.
func (s *Store) IdentitySignIn(ctx context.Context, id, subject string, step *PasskeyUse, sess *UISessionRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE user_identities SET subject = ?, last_used_at = ? WHERE id = ? AND (subject IS NULL OR subject = ?)`),
			subject, ts(Now()), id, subject)
		if isUniqueViolation(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		if step != nil {
			if err := s.usePasskey(ctx, tx, step); err != nil {
				return err
			}
		}
		return s.signedIn(ctx, tx, sess)
	})
}
