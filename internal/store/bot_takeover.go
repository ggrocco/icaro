package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// Handoffs (ADR 0056, ADR 0052): a bot's browser_handoff files a takeover
// request for its turn's delivery, and the turn ends with its deliveries
// waiting for a person instead of finished. They leave waiting only with
// the takeover: returned, they are queued again with a resume message as
// their prompt; cancelled, they are cancelled and their callers answered.
// A lease that ends without a person deciding (its viewer gone, or no
// input for too long) files the bot's request again, so an unanswered
// handoff waits like an approval.

// ResumeText is the prompt of a delivery a person handed back (ADR 0056).
const ResumeText = "The person returned control of the browser you handed them. Take a fresh snapshot to see what they did, then continue the request."

// handoffReason is the error column of a delivery waiting for a person.
const handoffReason = "handoff"

// activeOrParked are the delivery statuses a handoff still waits on.
var activeOrParked = []any{DeliveryQueued, DeliveryStarting, DeliveryRunning, DeliveryWaiting}

// turnHandoff returns the newest takeover a turn's deliveries asked for
// while the turn ran, or nil: requests from an earlier turn of the same
// delivery, already answered, are older than its claim.
func (s *Store) turnHandoff(ctx context.Context, tx *sql.Tx, turnID string) (*TakeoverRow, error) {
	t, err := scanTakeover(tx.QueryRowContext(ctx, s.rebind(`SELECT `+prefixed("t", takeoverCols)+`
		FROM computer_takeovers t JOIN bot_deliveries d ON d.id = t.delivery_id
		WHERE d.turn_id = ? AND d.status IN (?, ?) AND d.claimed_at IS NOT NULL AND t.created_at >= d.claimed_at
		ORDER BY t.created_at DESC, t.id DESC LIMIT 1`), turnID, DeliveryStarting, DeliveryRunning))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return t, err
}

// parkTurn moves a turn's active deliveries to waiting, linking the reply
// the turn left: nobody is answered and no step wakes until a person
// decides.
func (s *Store) parkTurn(ctx context.Context, tx *sql.Tx, turnID, replyID string) error {
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, reply_message_id = ?
		WHERE turn_id = ? AND status IN (?, ?)`), DeliveryWaiting, handoffReason, replyID, turnID, DeliveryStarting, DeliveryRunning)
	if err := wrote(res, err); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = ErrConflict
		}
		return err
	}
	return nil
}

// resumeTurn queues a parked turn's deliveries again, with one resume
// message as their prompt. The message carries the origin of the message
// that started the turn, so the resumed turn keeps that origin's trust,
// and names actor, who handed control back. Nothing parked is no error:
// the turn may still be running, and its end resumes it.
func (s *Store) resumeTurn(ctx context.Context, tx *sql.Tx, turnID, actor string, now time.Time) (bool, error) {
	var th BotThread
	var m BotMessage
	switch err := tx.QueryRowContext(ctx, s.rebind(`SELECT d.bot_id, d.thread_id, m.reply_to, m.origin_kind, m.origin_ref
		FROM bot_deliveries d JOIN bot_messages m ON m.id = d.message_id
		WHERE d.turn_id = ? AND d.status = ? ORDER BY d.created_at, d.id LIMIT 1`), turnID, DeliveryWaiting).Scan(
		&th.BotID, &th.ID, &m.ReplyTo, &m.OriginKind, &m.OriginRef); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	m.Role, m.Body, m.Actor = BotMessageIn, ResumeText, actor
	if err := s.insertBotMessage(ctx, tx, &m, &th, now); err != nil {
		return false, err
	}
	_, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = '', resume_message_id = ? WHERE turn_id = ? AND status = ?`),
		DeliveryQueued, m.ID, turnID, DeliveryWaiting)
	return err == nil, err
}

// cancelParked cancels a parked turn's deliveries with reason, in tx,
// answering their callers and waking their steps.
func (s *Store) cancelParked(ctx context.Context, tx *sql.Tx, where string, reason string, now time.Time, args ...any) error {
	where, args = where+` AND d.status = ?`, append(slices.Clone(args), DeliveryWaiting)
	ended, err := s.ending(ctx, tx, where, args...)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, finished_at = ? WHERE id IN (
		SELECT d.id FROM bot_deliveries d WHERE `+where+`)`), append([]any{DeliveryCancelled, reason, ts(now)}, args...)...); err != nil {
		return err
	}
	return s.answerCallers(ctx, tx, ended, botAnswer{status: DeliveryCancelled, err: reason}, now)
}

// endHandoffs ends, as outcome, every open takeover whose turn no longer
// waits on it: its deliveries ended some other way (cancelled, closed,
// archived, interrupted). Call it after they end.
func (s *Store) endHandoffs(ctx context.Context, tx *sql.Tx, outcome string, now time.Time) error {
	_, err := tx.ExecContext(ctx, s.rebind(`UPDATE computer_takeovers SET status = ?, outcome = ?, ended_at = ?
		WHERE status <> ? AND delivery_id <> '' AND NOT EXISTS (
			SELECT 1 FROM bot_deliveries d WHERE d.turn_id = computer_takeovers.delivery_id AND d.status IN (?, ?, ?, ?))`),
		append([]any{TakeoverEnded, outcome, ts(now), TakeoverEnded}, activeOrParked...)...)
	return err
}

// openTakeoverTx returns the computer's open takeover in tx.
func (s *Store) openTakeoverTx(ctx context.Context, tx *sql.Tx, computerID string) (*TakeoverRow, error) {
	return scanTakeover(tx.QueryRowContext(ctx, s.rebind(`SELECT `+takeoverCols+` FROM computer_takeovers WHERE computer_id = ? AND status <> ?`),
		computerID, TakeoverEnded))
}

// endTakeoverTx ends takeover t as outcome by compare-and-set from its
// status, recording actor as the person who decided when nobody held it.
func (s *Store) endTakeoverTx(ctx context.Context, tx *sql.Tx, t *TakeoverRow, outcome, actor string, now time.Time) error {
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE computer_takeovers SET status = ?, outcome = ?, ended_at = ?,
		actor = CASE WHEN actor = '' THEN ? ELSE actor END WHERE id = ? AND status = ?`),
		TakeoverEnded, outcome, ts(now), actor, t.ID, t.Status)
	if err := wrote(res, err); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = ErrConflict // it moved in between
		}
		return err
	}
	if t.Actor == "" {
		t.Actor = actor
	}
	t.Status, t.Outcome, t.EndedAt = TakeoverEnded, outcome, &now
	return nil
}

// ReturnTakeover ends the computer's open takeover, requested or active,
// as returned by actor, and queues the turn that asked for it again with
// the resume message, in one transaction. It reports whether a turn was
// resumed; one still running resumes when it ends. No open takeover is
// ErrNotFound.
func (s *Store) ReturnTakeover(ctx context.Context, computerID, actor string, now time.Time) (*TakeoverRow, bool, error) {
	var t *TakeoverRow
	resumed := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if t, err = s.openTakeoverTx(ctx, tx, computerID); err != nil {
			return err
		}
		if err := s.endTakeoverTx(ctx, tx, t, TakeoverReturned, actor, now); err != nil {
			return err
		}
		if t.DeliveryID != "" {
			resumed, err = s.resumeTurn(ctx, tx, t.DeliveryID, actor, now)
		}
		return err
	})
	return t, resumed, err
}

// CancelTakeover ends the computer's open takeover, requested or active,
// as outcome (cancelled or expired), and cancels the turn that asked for
// it with reason when it waits, answering its callers, in one
// transaction. A turn still running is cancelled when it ends. No open
// takeover is ErrNotFound.
func (s *Store) CancelTakeover(ctx context.Context, computerID, actor, outcome, reason string, now time.Time) (*TakeoverRow, error) {
	var t *TakeoverRow
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if t, err = s.openTakeoverTx(ctx, tx, computerID); err != nil {
			return err
		}
		if err := s.endTakeoverTx(ctx, tx, t, outcome, actor, now); err != nil {
			return err
		}
		if t.DeliveryID == "" {
			return nil
		}
		return s.cancelParked(ctx, tx, `d.turn_id = ?`, reason, now, t.DeliveryID)
	})
	return t, err
}

// ReleaseTakeover ends an active lease as outcome when nobody decided: its
// viewer is gone (cancelled) or sent no input for too long (expired). A
// bot's request stands again, filed anew, while its turn has not ended,
// and is returned as the second value. A lease no longer active is
// ErrConflict.
func (s *Store) ReleaseTakeover(ctx context.Context, id, outcome string, now time.Time) (ended, refiled *TakeoverRow, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		t, err := scanTakeover(tx.QueryRowContext(ctx, s.rebind(`SELECT `+takeoverCols+` FROM computer_takeovers WHERE id = ?`), id))
		if err != nil {
			return err
		}
		if t.Status != TakeoverActive {
			return ErrConflict
		}
		if err := s.endTakeoverTx(ctx, tx, t, outcome, "", now); err != nil {
			return err
		}
		ended = t
		if t.DeliveryID == "" {
			return nil
		}
		var waits int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM bot_deliveries WHERE turn_id = ? AND status IN (?, ?, ?)`),
			t.DeliveryID, DeliveryStarting, DeliveryRunning, DeliveryWaiting).Scan(&waits); err != nil || waits == 0 {
			return err
		}
		r := &TakeoverRow{ComputerID: t.ComputerID, RequestedBy: t.RequestedBy, DeliveryID: t.DeliveryID, Tab: t.Tab, Message: t.Message,
			Status: TakeoverRequested, CreatedAt: now}
		if err := s.insertTakeoverTx(ctx, tx, r); err != nil {
			return err
		}
		refiled = r
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return ended, refiled, nil
}

// insertTakeoverTx inserts t in tx, filling its id.
func (s *Store) insertTakeoverTx(ctx context.Context, tx *sql.Tx, t *TakeoverRow) error {
	t.ID = newTakeoverID()
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO computer_takeovers (`+takeoverCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`),
		t.ID, t.ComputerID, t.RequestedBy, t.DeliveryID, t.Tab, t.Message, t.Actor, t.Status, t.Outcome,
		ts(t.CreatedAt), tsPtr(t.StartedAt), tsPtr(t.EndedAt))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// CancelWaitingBotDelivery cancels a delivery waiting for a person with
// reason, answering its caller. When nothing of its turn waits any more,
// the takeover it asked for ends as outcome: cancelled when a person
// cancels the delivery, expired when its workflow step's deadline passes.
// A delivery in another status is ErrConflict; a missing one ErrNotFound.
func (s *Store) CancelWaitingBotDelivery(ctx context.Context, id, reason, outcome string) error {
	now := Now()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM bot_deliveries WHERE id = ? AND status = ?`), id, DeliveryWaiting).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := s.cancelParked(ctx, tx, `d.id = ?`, reason, now, id); err != nil {
			return err
		}
		return s.endHandoffs(ctx, tx, outcome, now)
	})
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.GetBotDelivery(ctx, id); gerr != nil {
			return gerr
		}
		return ErrConflict
	}
	return err
}

// handoffEnded is the error of a turn whose handoff a person ended before
// the turn did.
func handoffEnded(outcome string) string {
	if outcome == TakeoverExpired {
		return "the handoff expired"
	}
	return "a person cancelled the handoff"
}
