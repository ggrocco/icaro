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
	// Computer is the computer profile the bot's computer is built from
	// (ADR 0053); empty: the bot has no computer.
	Computer  string
	Status    string
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const botCols = `id, name, display_name, description, profile, instructions, computer, status, created_by, created_at, updated_at`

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
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO bots (`+botCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
			b.ID, b.Name, b.DisplayName, b.Description, b.Profile, b.Instructions, b.Computer, b.Status, b.CreatedBy, ts(now), ts(now))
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
// profile, instructions, computer profile). An archived bot is read-only: updating one is
// ErrConflict, and a missing one ErrNotFound.
func (s *Store) UpdateBot(ctx context.Context, b *BotRow) error {
	now := Now()
	res, err := s.exec(ctx, `UPDATE bots SET display_name = ?, description = ?, profile = ?, instructions = ?, computer = ?, updated_at = ?
		WHERE id = ? AND status <> ?`, b.DisplayName, b.Description, b.Profile, b.Instructions, b.Computer, ts(now), b.ID, BotArchived)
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
// from, so a concurrent change cannot be overwritten. Archiving a bot
// cancels its queued deliveries with archiveReason, answering the callers
// of delegated ones (ADR 0052), in the same transaction: an archived bot
// claims nothing again. A bot in another status is ErrConflict; a missing
// one ErrNotFound.
func (s *Store) SetBotStatus(ctx context.Context, id, status string, from ...string) error {
	if len(from) == 0 {
		return errors.New("SetBotStatus needs at least one status to move from")
	}
	now := Now()
	args := []any{status, ts(now), id}
	for _, f := range from {
		args = append(args, f)
	}
	var res sql.Result
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		res, err = tx.ExecContext(ctx, s.rebind(`UPDATE bots SET status = ?, updated_at = ? WHERE id = ? AND status IN (`+placeholders(len(from))+`)`), args...)
		if err != nil || status != BotArchived {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return s.cancelBotQueue(ctx, tx, id, archiveReason, now)
	})
	if err != nil {
		return err
	}
	return s.botChanged(ctx, res, id)
}

// archiveReason and deleteReason end what a bot left queued.
const (
	archiveReason = "the bot was archived"
	deleteReason  = "the bot was deleted"
)

// cancelBotQueue cancels a bot's queued deliveries and those waiting for
// a person with reason, in tx, answering the callers of delegated ones and
// ending their handoffs.
func (s *Store) cancelBotQueue(ctx context.Context, tx *sql.Tx, botID, reason string, now time.Time) error {
	ended, err := s.ending(ctx, tx, `d.bot_id = ? AND d.status IN (?, ?)`, botID, DeliveryQueued, DeliveryWaiting)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, finished_at = ? WHERE bot_id = ? AND status IN (?, ?)`),
		DeliveryCancelled, reason, ts(now), botID, DeliveryQueued, DeliveryWaiting); err != nil {
		return err
	}
	if err := s.answerCallers(ctx, tx, ended, botAnswer{status: DeliveryCancelled, err: reason}, now); err != nil {
		return err
	}
	return s.endHandoffs(ctx, tx, TakeoverCancelled, now)
}

// DeleteBot removes a bot with its inbox. The callers of its unfinished
// delegated deliveries are answered first: it was deleted.
func (s *Store) DeleteBot(ctx context.Context, id string) error {
	now := Now()
	return s.tx(ctx, func(tx *sql.Tx) error {
		ended, err := s.ending(ctx, tx, `d.bot_id = ? AND d.status IN (?, ?, ?, ?)`, id, DeliveryQueued, DeliveryStarting, DeliveryRunning, DeliveryWaiting)
		if err != nil {
			return err
		}
		if err := s.answerCallers(ctx, tx, ended, botAnswer{status: DeliveryCancelled, err: deleteReason}, now); err != nil {
			return err
		}
		if err := deleteComputers(ctx, s, tx, `owner_kind = ? AND owner_id = ?`, ComputerOwnerBot, id); err != nil {
			return err
		}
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
	return s.changed(ctx, res, `SELECT 1 FROM bots WHERE id = ?`, id)
}

func scanBot(sc scanner) (*BotRow, error) {
	var b BotRow
	var created, updated string
	if err := sc.Scan(&b.ID, &b.Name, &b.DisplayName, &b.Description, &b.Profile, &b.Instructions, &b.Computer, &b.Status, &b.CreatedBy, &created, &updated); err != nil {
		return nil, err
	}
	b.CreatedAt, b.UpdatedAt = parseTS(created), parseTS(updated)
	return &b, nil
}
