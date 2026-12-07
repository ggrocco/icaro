package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Bot statuses (ADR 0051). An active bot claims work; a paused one keeps
// its queue but claims nothing; an archived one is stopped and read-only.
const (
	BotActive   = "active"
	BotPaused   = "paused"
	BotArchived = "archived"
)

// BotRow is a persistent bot identity (ADR 0051).
type BotRow struct {
	ID           string
	Name         string
	DisplayName  string
	Description  string
	Profile      string
	Instructions string
	Status       string
	CreatedBy    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

const botCols = `id, name, display_name, description, profile, instructions, status, created_by, created_at, updated_at`

// CreateBot inserts a bot. A name that is taken is ErrConflict.
func (s *Store) CreateBot(ctx context.Context, b *BotRow) error {
	now := Now()
	if b.ID == "" {
		b.ID = "b_" + strings.ToLower(NewID())
	}
	if b.Status == "" {
		b.Status = BotActive
	}
	b.CreatedAt, b.UpdatedAt = now, now
	// A bot is created with its main thread (ADR 0052).
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO bots (`+botCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`),
			b.ID, b.Name, b.DisplayName, b.Description, b.Profile, b.Instructions, b.Status, b.CreatedBy, ts(now), ts(now))
		if isUniqueViolation(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		return s.insertBotThread(ctx, tx, &BotThread{BotID: b.ID, Kind: BotThreadMain, Title: "Main"}, now)
	})
}

// GetBot fetches a bot by id or, failing that, by name.
func (s *Store) GetBot(ctx context.Context, ref string) (*BotRow, error) {
	b, err := scanBot(s.queryRow(ctx, `SELECT `+botCols+` FROM bots WHERE id = ? OR name = ? ORDER BY CASE WHEN id = ? THEN 0 ELSE 1 END LIMIT 1`, ref, ref, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

// ListBots returns bots ordered by name; archived ones only with all.
func (s *Store) ListBots(ctx context.Context, all bool) ([]*BotRow, error) {
	q := `SELECT ` + botCols + ` FROM bots`
	var args []any
	if !all {
		q += ` WHERE status <> ?`
		args = append(args, BotArchived)
	}
	rows, err := s.query(ctx, q+` ORDER BY name`, args...)
	return scanRows(rows, err, scanBot)
}

// UpdateBot writes a bot's editable fields (display name, description,
// profile, instructions). An archived bot is read-only: updating one is
// ErrConflict, and a missing one ErrNotFound.
func (s *Store) UpdateBot(ctx context.Context, b *BotRow) error {
	now := Now()
	res, err := s.exec(ctx, `UPDATE bots SET display_name = ?, description = ?, profile = ?, instructions = ?, updated_at = ?
		WHERE id = ? AND status <> ?`, b.DisplayName, b.Description, b.Profile, b.Instructions, ts(now), b.ID, BotArchived)
	if err != nil {
		return err
	}
	if err := s.botChanged(ctx, res, b.ID); err != nil {
		return err
	}
	b.UpdatedAt = now
	return nil
}

// SetBotStatus moves a bot to status with a compare-and-set from one of
// from, so a concurrent change cannot be overwritten. A bot in another
// status is ErrConflict; a missing one ErrNotFound.
func (s *Store) SetBotStatus(ctx context.Context, id, status string, from ...string) error {
	if len(from) == 0 {
		return errors.New("SetBotStatus needs at least one status to move from")
	}
	args := []any{status, ts(Now()), id}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := s.exec(ctx, `UPDATE bots SET status = ?, updated_at = ? WHERE id = ? AND status IN (`+placeholders(len(from))+`)`, args...)
	if err != nil {
		return err
	}
	return s.botChanged(ctx, res, id)
}

// DeleteBot removes a bot with its inbox.
func (s *Store) DeleteBot(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		// Children first, as DeleteChat does, so both backends behave alike.
		for _, q := range []string{`DELETE FROM bot_deliveries WHERE bot_id = ?`, `DELETE FROM bot_messages WHERE bot_id = ?`, `DELETE FROM bot_threads WHERE bot_id = ?`} {
			if _, err := tx.ExecContext(ctx, s.rebind(q), id); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM bots WHERE id = ?`), id)
		return wrote(res, err)
	})
}

// botChanged turns an update that changed no row into ErrNotFound when the
// bot does not exist, and ErrConflict when it exists in a status the
// update excluded.
func (s *Store) botChanged(ctx context.Context, res sql.Result, id string) error {
	n, err := res.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	var one int
	switch err := s.queryRow(ctx, `SELECT 1 FROM bots WHERE id = ?`, id).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	}
	return ErrConflict
}

func scanBot(sc scanner) (*BotRow, error) {
	var b BotRow
	var created, updated string
	if err := sc.Scan(&b.ID, &b.Name, &b.DisplayName, &b.Description, &b.Profile, &b.Instructions, &b.Status, &b.CreatedBy, &created, &updated); err != nil {
		return nil, err
	}
	b.CreatedAt, b.UpdatedAt = parseTS(created), parseTS(updated)
	return &b, nil
}
