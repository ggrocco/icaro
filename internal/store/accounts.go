package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// User statuses (ADR 0062).
const (
	UserPending  = "pending"
	UserActive   = "active"
	UserDisabled = "disabled"
)

// User code kinds.
const (
	CodeEnroll   = "enroll"
	CodeLogin    = "login"
	CodeRecovery = "recovery"
)

// UserRow is an account.
type UserRow struct {
	ID           string
	Name         string
	DisplayName  string
	Scope        string
	Status       string
	Handle       string // WebAuthn user handle, base64url
	FailedLogins int
	LockedUntil  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	LastLoginAt  *time.Time
}

// PasskeyRow is a registered passkey.
type PasskeyRow struct {
	ID             string // credential ID, base64url
	UserID         string
	Name           string
	PublicKey      []byte
	Alg            int64
	SignCount      int64
	AAGUID         string
	BackupEligible bool
	BackupState    bool
	Transports     string // comma-separated
	CreatedAt      time.Time
	LastUsedAt     *time.Time
}

// UserCodeRow is a single-use code; ID is its SHA-256.
type UserCodeRow struct {
	ID        string
	UserID    string
	Kind      string
	ExpiresAt *time.Time
	CreatedAt time.Time
}

// AuthFlowRow is a ceremony in progress; ID is the SHA-256 of its token.
type AuthFlowRow struct {
	ID        string
	Kind      string
	UserID    string
	Challenge []byte
	Data      []byte
	ExpiresAt time.Time
	CreatedAt time.Time
}

// TOTPRow is a user's sealed TOTP secret.
type TOTPRow struct {
	UserID   string
	SecretCT []byte
	LastStep int64
}

// Activation is what finishing enrollment writes, all at once.
type Activation struct {
	UserID     string
	EnrollCode string // hash of the enrollment code to consume
	Passkey    *PasskeyRow
	TOTP       *TOTPRow
	Recovery   []string // hashes
	Session    *UISessionRow
}

const userCols = `id, name, display_name, scope, status, handle, failed_logins, locked_until, created_at, updated_at, last_login_at`

func scanUser(sc interface{ Scan(...any) error }) (*UserRow, error) {
	var u UserRow
	var locked, last sql.NullString
	var created, updated string
	err := sc.Scan(&u.ID, &u.Name, &u.DisplayName, &u.Scope, &u.Status, &u.Handle, &u.FailedLogins, &locked, &created, &updated, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.LockedUntil, u.LastLoginAt = parseTSPtr(locked), parseTSPtr(last)
	u.CreatedAt, u.UpdatedAt = parseTS(created), parseTS(updated)
	return &u, nil
}

// CreateUser inserts a user and, when code is set, its first code (the
// enrollment link) in one transaction. A taken name is ErrConflict.
func (s *Store) CreateUser(ctx context.Context, u *UserRow, code *UserCodeRow) error {
	u.CreatedAt = Now()
	u.UpdatedAt = u.CreatedAt
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO users (`+userCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
			u.ID, u.Name, u.DisplayName, u.Scope, u.Status, u.Handle, 0, nil, ts(u.CreatedAt), ts(u.UpdatedAt), nil)
		if isUniqueViolation(err) {
			return ErrConflict
		}
		if err != nil || code == nil {
			return err
		}
		return s.insertCode(ctx, tx, code)
	})
}

// GetUser returns a user by name.
func (s *Store) GetUser(ctx context.Context, name string) (*UserRow, error) {
	return scanUser(s.queryRow(ctx, `SELECT `+userCols+` FROM users WHERE name = ?`, name))
}

// GetUserByID returns a user by ID.
func (s *Store) GetUserByID(ctx context.Context, id string) (*UserRow, error) {
	return scanUser(s.queryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// ListUsers returns every user by name.
func (s *Store) ListUsers(ctx context.Context) ([]*UserRow, error) {
	rows, err := s.query(ctx, `SELECT `+userCols+` FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*UserRow
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// updateUser runs one UPDATE on a user by ID and, when endSessions is set,
// ends the user's browser sessions in the same transaction.
func (s *Store) updateUser(ctx context.Context, id string, endSessions bool, q string, args ...any) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(q), args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		if !endSessions {
			return nil
		}
		_, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM ui_sessions WHERE user_id = ?`), id)
		return err
	})
}

// SetUserDisplayName changes a user's display name.
func (s *Store) SetUserDisplayName(ctx context.Context, id, display string) error {
	return s.updateUser(ctx, id, false, `UPDATE users SET display_name = ?, updated_at = ? WHERE id = ?`, display, ts(Now()), id)
}

// SetUserScope changes a user's scope and ends their sessions, which carry
// the old scope.
func (s *Store) SetUserScope(ctx context.Context, id, scope string) error {
	return s.updateUser(ctx, id, true, `UPDATE users SET scope = ?, updated_at = ? WHERE id = ?`, scope, ts(Now()), id)
}

// DisableUser disables an active or pending user and ends their sessions.
// A disabled user's codes stop working because sign-in checks the status.
func (s *Store) DisableUser(ctx context.Context, id string) error {
	return s.updateUser(ctx, id, true, `UPDATE users SET status = ?, updated_at = ? WHERE id = ?`, UserDisabled, ts(Now()), id)
}

// EnableUser makes a disabled user active again, or pending when they
// never finished enrolling (they have no passkey).
func (s *Store) EnableUser(ctx context.Context, id string) error {
	return s.updateUser(ctx, id, false, `UPDATE users SET status = CASE WHEN EXISTS (SELECT 1 FROM user_passkeys WHERE user_id = ?) THEN ? ELSE ? END,
		failed_logins = 0, locked_until = NULL, updated_at = ? WHERE id = ? AND status = ?`, id, UserActive, UserPending, ts(Now()), id, UserDisabled)
}

// deleteFactors removes everything that lets a user sign in.
func (s *Store) deleteFactors(ctx context.Context, tx *sql.Tx, id string) error {
	for _, q := range []string{
		`DELETE FROM ui_sessions WHERE user_id = ?`,
		`DELETE FROM user_passkeys WHERE user_id = ?`,
		`DELETE FROM user_totp WHERE user_id = ?`,
		`DELETE FROM user_codes WHERE user_id = ?`,
		`DELETE FROM auth_flows WHERE user_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, s.rebind(q), id); err != nil {
			return err
		}
	}
	return nil
}

// ResetUser deletes a user's passkeys, TOTP, codes, flows and sessions,
// sets them back to pending, and stores a new enrollment code.
func (s *Store) ResetUser(ctx context.Context, id string, code *UserCodeRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE users SET status = ?, failed_logins = 0, locked_until = NULL, updated_at = ? WHERE id = ?`), UserPending, ts(Now()), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		if err := s.deleteFactors(ctx, tx, id); err != nil {
			return err
		}
		return s.insertCode(ctx, tx, code)
	})
}

// DeleteUser removes a user and everything of theirs.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := s.deleteFactors(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM users WHERE id = ?`), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		return nil
	})
}

// RecordLoginFailure counts a failed sign-in. At max consecutive failures
// the user is locked until now+lock and the count starts again. It
// returns whether this failure locked the account.
func (s *Store) RecordLoginFailure(ctx context.Context, id string, max int, lock time.Duration) (bool, error) {
	locked := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE users SET failed_logins = failed_logins + 1 WHERE id = ?`), id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE users SET failed_logins = 0, locked_until = ? WHERE id = ? AND failed_logins >= ?`), ts(Now().Add(lock)), id, max)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		locked = n == 1
		return nil
	})
	return locked, err
}

// signedIn writes a session and resets the failure count.
func (s *Store) signedIn(ctx context.Context, tx *sql.Tx, sess *UISessionRow) error {
	sess.CreatedAt = Now()
	if _, err := tx.ExecContext(ctx, s.rebind(insertUISession), uiSessionArgs(sess)...); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, s.rebind(`UPDATE users SET failed_logins = 0, locked_until = NULL, last_login_at = ? WHERE id = ?`), ts(Now()), sess.UserID)
	return err
}

// ActivateUser finishes enrollment atomically: it consumes the enrollment
// code, moves the user from pending to active, stores the passkey, the
// TOTP secret and the recovery codes, and opens the session. A code
// already used, or a user no longer pending, is ErrNotFound and writes
// nothing.
func (s *Store) ActivateUser(ctx context.Context, a *Activation) error {
	now := Now()
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_codes WHERE id = ? AND user_id = ? AND kind = ? AND expires_at > ?`), a.EnrollCode, a.UserID, CodeEnroll, ts(now))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		res, err = tx.ExecContext(ctx, s.rebind(`UPDATE users SET status = ?, updated_at = ? WHERE id = ? AND status = ?`), UserActive, ts(now), a.UserID, UserPending)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		if err := s.insertPasskey(ctx, tx, a.Passkey); err != nil {
			return err
		}
		if err := s.putTOTP(ctx, tx, a.TOTP); err != nil {
			return err
		}
		if err := s.replaceRecovery(ctx, tx, a.UserID, a.Recovery); err != nil {
			return err
		}
		return s.signedIn(ctx, tx, a.Session)
	})
}

// --- passkeys ---

//nolint:gosec // G101: column names, not a credential
const passkeyCols = `id, user_id, name, public_key, alg, sign_count, aaguid, backup_eligible, backup_state, transports, created_at, last_used_at`

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Store) insertPasskey(ctx context.Context, tx *sql.Tx, p *PasskeyRow) error {
	p.CreatedAt = Now()
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO user_passkeys (`+passkeyCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`),
		p.ID, p.UserID, p.Name, p.PublicKey, p.Alg, p.SignCount, p.AAGUID, b2i(p.BackupEligible), b2i(p.BackupState), p.Transports, ts(p.CreatedAt), nil)
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// AddPasskey stores another passkey for an active user.
func (s *Store) AddPasskey(ctx context.Context, p *PasskeyRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return s.insertPasskey(ctx, tx, p) })
}

func scanPasskey(sc interface{ Scan(...any) error }) (*PasskeyRow, error) {
	var p PasskeyRow
	var be, bs int
	var created string
	var used sql.NullString
	err := sc.Scan(&p.ID, &p.UserID, &p.Name, &p.PublicKey, &p.Alg, &p.SignCount, &p.AAGUID, &be, &bs, &p.Transports, &created, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.BackupEligible, p.BackupState = be != 0, bs != 0
	p.CreatedAt, p.LastUsedAt = parseTS(created), parseTSPtr(used)
	return &p, nil
}

// GetPasskey returns a passkey by credential ID.
func (s *Store) GetPasskey(ctx context.Context, id string) (*PasskeyRow, error) {
	return scanPasskey(s.queryRow(ctx, `SELECT `+passkeyCols+` FROM user_passkeys WHERE id = ?`, id))
}

// ListPasskeys returns a user's passkeys, oldest first.
func (s *Store) ListPasskeys(ctx context.Context, userID string) ([]*PasskeyRow, error) {
	rows, err := s.query(ctx, `SELECT `+passkeyCols+` FROM user_passkeys WHERE user_id = ? ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*PasskeyRow
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ErrLastPasskey refuses deleting a user's only passkey.
var ErrLastPasskey = errors.New("store: the last passkey cannot be removed")

// DeletePasskey removes one of a user's passkeys, never the last one.
func (s *Store) DeletePasskey(ctx context.Context, userID, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM user_passkeys WHERE user_id = ?`), userID).Scan(&n); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_passkeys WHERE id = ? AND user_id = ?`), id, userID)
		if err != nil {
			return err
		}
		if d, _ := res.RowsAffected(); d != 1 {
			return ErrNotFound
		}
		if n <= 1 {
			return ErrLastPasskey
		}
		return nil
	})
}

// PasskeySignIn records a passkey's use by compare-and-set on its sign
// count (a concurrent use of the same assertion loses) and opens the
// session, in one transaction. A lost race is ErrConflict.
func (s *Store) PasskeySignIn(ctx context.Context, id string, oldCount, newCount int64, backupState bool, sess *UISessionRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := s.usePasskey(ctx, tx, &PasskeyUse{ID: id, OldCount: oldCount, NewCount: newCount, BackupState: backupState}); err != nil {
			return err
		}
		return s.signedIn(ctx, tx, sess)
	})
}

func (s *Store) usePasskey(ctx context.Context, tx *sql.Tx, u *PasskeyUse) error {
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE user_passkeys SET sign_count = ?, backup_state = ?, last_used_at = ? WHERE id = ? AND sign_count = ?`),
		u.NewCount, b2i(u.BackupState), ts(Now()), u.ID, u.OldCount)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	return nil
}

// --- TOTP ---

func (s *Store) putTOTP(ctx context.Context, tx *sql.Tx, t *TOTPRow) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_totp WHERE user_id = ?`), t.UserID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO user_totp (user_id, secret_ct, last_step, created_at) VALUES (?,?,?,?)`), t.UserID, t.SecretCT, t.LastStep, ts(Now()))
	return err
}

// PutTOTP replaces a user's TOTP secret.
func (s *Store) PutTOTP(ctx context.Context, t *TOTPRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return s.putTOTP(ctx, tx, t) })
}

// GetTOTP returns a user's TOTP secret.
func (s *Store) GetTOTP(ctx context.Context, userID string) (*TOTPRow, error) {
	t := TOTPRow{UserID: userID}
	err := s.queryRow(ctx, `SELECT secret_ct, last_step FROM user_totp WHERE user_id = ?`, userID).Scan(&t.SecretCT, &t.LastStep)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// FallbackSignIn finishes a code-plus-TOTP sign-in atomically: the TOTP
// step must be later than the last accepted one (replay is ErrConflict),
// the code must be an unexpired one of the user's of an accepted kind
// (else ErrNotFound), and the session is opened. Nothing is written
// unless all of it holds.
func (s *Store) FallbackSignIn(ctx context.Context, userID, codeHash string, kinds []string, step int64, sess *UISessionRow) (kind string, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE user_totp SET last_step = ? WHERE user_id = ? AND last_step < ?`), step, userID, step)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		var exp sql.NullString
		err = tx.QueryRowContext(ctx, s.rebind(`SELECT kind, expires_at FROM user_codes WHERE id = ? AND user_id = ?`), codeHash, userID).Scan(&kind, &exp)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		ok := false
		for _, k := range kinds {
			ok = ok || k == kind
		}
		if e := parseTSPtr(exp); !ok || (e != nil && !e.After(Now())) {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_codes WHERE id = ?`), codeHash); err != nil {
			return err
		}
		return s.signedIn(ctx, tx, sess)
	})
	return kind, err
}

// AdvanceTOTP accepts a TOTP step for a user if it is later than the last
// one accepted; it reports whether it was.
func (s *Store) AdvanceTOTP(ctx context.Context, userID string, step int64) (bool, error) {
	res, err := s.exec(ctx, `UPDATE user_totp SET last_step = ? WHERE user_id = ? AND last_step < ?`, step, userID, step)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// --- codes ---

func (s *Store) insertCode(ctx context.Context, tx *sql.Tx, c *UserCodeRow) error {
	c.CreatedAt = Now()
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO user_codes (id, user_id, kind, expires_at, created_at) VALUES (?,?,?,?,?)`),
		c.ID, c.UserID, c.Kind, tsPtr(c.ExpiresAt), ts(c.CreatedAt))
	return err
}

// CreateUserCode stores a single-use code.
func (s *Store) CreateUserCode(ctx context.Context, c *UserCodeRow) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return s.insertCode(ctx, tx, c) })
}

// GetUserCode returns an unexpired code of kind.
func (s *Store) GetUserCode(ctx context.Context, id, kind string) (*UserCodeRow, error) {
	c := UserCodeRow{ID: id, Kind: kind}
	var exp sql.NullString
	var created string
	err := s.queryRow(ctx, `SELECT user_id, expires_at, created_at FROM user_codes WHERE id = ? AND kind = ? AND (expires_at IS NULL OR expires_at > ?)`, id, kind, ts(Now())).
		Scan(&c.UserID, &exp, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.ExpiresAt, c.CreatedAt = parseTSPtr(exp), parseTS(created)
	return &c, nil
}

func (s *Store) replaceRecovery(ctx context.Context, tx *sql.Tx, userID string, hashes []string) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_codes WHERE user_id = ? AND kind = ?`), userID, CodeRecovery); err != nil {
		return err
	}
	for _, h := range hashes {
		if err := s.insertCode(ctx, tx, &UserCodeRow{ID: h, UserID: userID, Kind: CodeRecovery}); err != nil {
			return err
		}
	}
	return nil
}

// ReplaceRecoveryCodes swaps a user's recovery codes for new ones.
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID string, hashes []string) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return s.replaceRecovery(ctx, tx, userID, hashes) })
}

// CountUserCodes counts a user's unexpired codes of kind.
func (s *Store) CountUserCodes(ctx context.Context, userID, kind string) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM user_codes WHERE user_id = ? AND kind = ? AND (expires_at IS NULL OR expires_at > ?)`, userID, kind, ts(Now())).Scan(&n)
	return n, err
}

// --- flows ---

// CreateAuthFlow stores a ceremony in progress.
func (s *Store) CreateAuthFlow(ctx context.Context, f *AuthFlowRow) error {
	f.CreatedAt = Now()
	_, err := s.exec(ctx, `INSERT INTO auth_flows (id, kind, user_id, challenge, data, expires_at, created_at) VALUES (?,?,?,?,?,?,?)`,
		f.ID, f.Kind, nullStr(f.UserID), f.Challenge, f.Data, ts(f.ExpiresAt), ts(f.CreatedAt))
	return err
}

// ConsumeAuthFlow deletes an unexpired flow of kind and returns it, so a
// challenge is answered at most once, even under concurrent requests.
func (s *Store) ConsumeAuthFlow(ctx context.Context, id, kind string) (*AuthFlowRow, error) {
	f := AuthFlowRow{ID: id, Kind: kind}
	var user sql.NullString
	var exp, created string
	err := s.queryRow(ctx, `SELECT user_id, challenge, data, expires_at, created_at FROM auth_flows WHERE id = ? AND kind = ? AND expires_at > ?`, id, kind, ts(Now())).
		Scan(&user, &f.Challenge, &f.Data, &exp, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	res, err := s.exec(ctx, `DELETE FROM auth_flows WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrNotFound
	}
	f.UserID, f.ExpiresAt, f.CreatedAt = user.String, parseTS(exp), parseTS(created)
	return &f, nil
}

// PurgeAuth deletes expired flows and codes.
func (s *Store) PurgeAuth(ctx context.Context) error {
	now := ts(Now())
	if _, err := s.exec(ctx, `DELETE FROM auth_flows WHERE expires_at <= ?`, now); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM user_codes WHERE expires_at IS NOT NULL AND expires_at <= ?`, now)
	return err
}

// DeleteUserSessions ends every browser session of a user.
func (s *Store) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := s.exec(ctx, `DELETE FROM ui_sessions WHERE user_id = ?`, userID)
	return err
}
