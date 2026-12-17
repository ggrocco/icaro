package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// A bot's inbox (ADR 0052): threads, the messages posted to them and the
// deliveries the bot acts on.

// Thread kinds and statuses.
const (
	BotThreadMain   = "main"
	BotThreadTask   = "task"
	BotThreadOpen   = "open"
	BotThreadClosed = "closed"
)

// Message roles: text posted to a bot, or the bot's reply.
const (
	BotMessageIn    = "in"
	BotMessageReply = "reply"
)

// Delivery statuses. queued → starting → running → completed | failed |
// interrupted | cancelled | waiting; waiting → queued | cancelled.
const (
	DeliveryQueued      = "queued"
	DeliveryStarting    = "starting"
	DeliveryRunning     = "running"
	DeliveryCompleted   = "completed"
	DeliveryFailed      = "failed"
	DeliveryInterrupted = "interrupted"
	DeliveryCancelled   = "cancelled"
	DeliveryWaiting     = "waiting"
)

// BotThread is one CLI conversation of a bot.
type BotThread struct {
	ID             string
	BotID          string
	Kind           string
	Title          string
	Key            string
	OpenedByKind   string
	OpenedByRef    string
	ConversationID string
	Status         string
	CreatedAt      time.Time
	LastActivityAt time.Time
}

// BotMessage is text posted to a bot's thread, or the bot's reply.
type BotMessage struct {
	ID          string
	BotID       string
	ThreadID    string
	Role        string
	Body        string
	Attachments string // JSON array of workspace paths
	ReplyTo     string
	OriginKind  string
	OriginRef   string
	Actor       string
	CreatedAt   time.Time
}

// BotDelivery is one inbound message the bot must act on.
type BotDelivery struct {
	ID               string
	MessageID        string
	BotID            string
	ThreadID         string
	Status           string
	Error            string
	ReplyMessageID   string
	TurnID           string
	ParentDeliveryID string
	RootDeliveryID   string
	Depth            int
	// ResumeMessageID is the resume message a person's hand-back queued
	// it with (ADR 0056); its turn reads that message instead.
	ResumeMessageID string
	CreatedAt       time.Time
	ClaimedAt       *time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
}

// DeliveryActive reports whether a delivery holds its thread: claimed for
// a turn that has not ended.
func DeliveryActive(status string) bool {
	return status == DeliveryStarting || status == DeliveryRunning
}

const (
	botThreadCols   = `id, bot_id, kind, title, thread_key, opened_by_kind, opened_by_ref, conversation_id, status, created_at, last_activity_at`
	botMessageCols  = `id, bot_id, thread_id, role, body, attachments_json, reply_to, origin_kind, origin_ref, actor, created_at`
	botDeliveryCols = `id, message_id, bot_id, thread_id, status, error, reply_message_id, turn_id, parent_delivery_id, root_delivery_id, depth, created_at, claimed_at, started_at, finished_at, resume_message_id`
	// promptMessage is the message a delivery's turn reads: its resume
	// message once a person handed it back, else the one it delivers.
	promptMessage = `CASE WHEN d.resume_message_id <> '' THEN d.resume_message_id ELSE d.message_id END`
)

// scanRows scans every row of a query with scan, closing the rows.
func scanRows[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// prefixed qualifies each of cols with alias.
func prefixed(alias, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, p := range parts {
		parts[i] = alias + "." + p
	}
	return strings.Join(parts, ", ")
}

func newBotThreadID() string { return "t_" + strings.ToLower(NewID()) }

// insertBotThread inserts t, filling its id and times. A key taken by an
// open thread of the bot is ErrConflict.
func (s *Store) insertBotThread(ctx context.Context, tx *sql.Tx, t *BotThread, now time.Time) error {
	if t.ID == "" {
		t.ID = newBotThreadID()
	}
	if t.Status == "" {
		t.Status = BotThreadOpen
	}
	t.CreatedAt, t.LastActivityAt = now, now
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO bot_threads (`+botThreadCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
		t.ID, t.BotID, t.Kind, t.Title, t.Key, t.OpenedByKind, t.OpenedByRef, t.ConversationID, t.Status, ts(now), ts(now))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// GetBotThread fetches a thread.
func (s *Store) GetBotThread(ctx context.Context, id string) (*BotThread, error) {
	t, err := scanBotThread(s.queryRow(ctx, `SELECT `+botThreadCols+` FROM bot_threads WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// MainBotThread returns a bot's main thread.
func (s *Store) MainBotThread(ctx context.Context, botID string) (*BotThread, error) {
	t, err := scanBotThread(s.queryRow(ctx, `SELECT `+botThreadCols+` FROM bot_threads WHERE bot_id = ? AND kind = ?`, botID, BotThreadMain))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// OpenBotThreadByKey returns a bot's open thread with key.
func (s *Store) OpenBotThreadByKey(ctx context.Context, botID, key string) (*BotThread, error) {
	t, err := scanBotThread(s.queryRow(ctx, `SELECT `+botThreadCols+` FROM bot_threads WHERE bot_id = ? AND thread_key = ? AND status = ?`, botID, key, BotThreadOpen))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// ListBotThreads returns a bot's threads, the main thread first and then
// the most recently active; closed ones only with all.
func (s *Store) ListBotThreads(ctx context.Context, botID string, all bool) ([]*BotThread, error) {
	q := `SELECT ` + botThreadCols + ` FROM bot_threads WHERE bot_id = ?`
	args := []any{botID}
	if !all {
		q += ` AND status = ?`
		args = append(args, BotThreadOpen)
	}
	rows, err := s.query(ctx, q+` ORDER BY CASE WHEN kind = 'main' THEN 0 ELSE 1 END, last_activity_at DESC, id DESC`, args...)
	return scanRows(rows, err, scanBotThread)
}

// BotPost is a message posted to a bot: its thread (inserted when its id
// is empty), the message and its delivery.
type BotPost struct {
	Thread   *BotThread
	Message  *BotMessage
	Delivery *BotDelivery
	// MaxPerRoot, when > 0, bounds the deliveries of Delivery's chain
	// (its RootDeliveryID), this one included.
	MaxPerRoot int
	// IdempotencyKey, when set, makes a post under a key already used
	// return that post's delivery, storing nothing new.
	IdempotencyKey string
	// Step, when set, books the delivery on a bot step's run (ADR 0052).
	Step *BotStepBooking
}

// BotStepBooking is the bot step whose delivery a post is.
type BotStepBooking struct {
	RunID, StepID string
}

// PostBotMessage stores a message and its queued delivery in one
// transaction, opening p.Thread first when it is new. A new thread with a
// key continues the bot's open thread with that key instead, when there
// is one, and p.Thread becomes it. A closed thread, or a thread of
// another bot, is ErrConflict. The delivery keeps an id it was given. A
// post past p.MaxPerRoot is ErrBotRootBudget and stores nothing. A post
// under a used p.IdempotencyKey fills p.Delivery with that post's
// delivery instead. p.Step's step run records the delivery in the same
// transaction either way. A concurrent post that opened the same keyed
// thread, or used the same key, first is ErrConflict too: posting again
// finds them.
func (s *Store) PostBotMessage(ctx context.Context, p BotPost) error {
	now := Now()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		t, d := p.Thread, p.Delivery
		if p.IdempotencyKey != "" {
			old, err := scanBotDelivery(tx.QueryRowContext(ctx, s.rebind(`SELECT `+botDeliveryCols+` FROM bot_deliveries WHERE idempotency_key = ?`), p.IdempotencyKey))
			switch {
			case err == nil:
				*d = *old
				return s.bookBotStep(ctx, tx, p.Step, d.ID)
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		if p.MaxPerRoot > 0 && d.RootDeliveryID != "" {
			if err := s.rootBudget(ctx, tx, d.RootDeliveryID, p.MaxPerRoot); err != nil {
				return err
			}
		}
		if t.ID == "" && t.Key != "" {
			open, err := scanBotThread(tx.QueryRowContext(ctx, s.rebind(`SELECT `+botThreadCols+` FROM bot_threads WHERE bot_id = ? AND thread_key = ? AND status = ?`),
				t.BotID, t.Key, BotThreadOpen))
			switch {
			case err == nil:
				*t = *open
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		if t.ID == "" {
			if err := s.insertBotThread(ctx, tx, t, now); err != nil {
				return err
			}
		} else {
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_threads SET last_activity_at = ? WHERE id = ? AND bot_id = ? AND status = ?`),
				ts(now), t.ID, t.BotID, BotThreadOpen)
			if err := wrote(res, err); err != nil {
				if errors.Is(err, ErrNotFound) {
					err = ErrConflict
				}
				return err
			}
			t.LastActivityAt = now
		}
		m := p.Message
		if err := s.insertBotMessage(ctx, tx, m, t, now); err != nil {
			return err
		}
		if d.ID == "" {
			d.ID = NewBotDeliveryID()
		}
		d.MessageID, d.BotID, d.ThreadID, d.Status, d.CreatedAt = m.ID, m.BotID, t.ID, DeliveryQueued, now
		if d.RootDeliveryID == "" {
			d.RootDeliveryID = d.ID
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO bot_deliveries (id, message_id, bot_id, thread_id, status, parent_delivery_id, root_delivery_id, depth, created_at, idempotency_key)
			VALUES (?,?,?,?,?,?,?,?,?,?)`), d.ID, d.MessageID, d.BotID, d.ThreadID, d.Status, d.ParentDeliveryID, d.RootDeliveryID, d.Depth, ts(now), nullStr(p.IdempotencyKey)); err != nil {
			return err
		}
		return s.bookBotStep(ctx, tx, p.Step, d.ID)
	})
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// bookBotStep records a bot step's delivery on its step run, in tx.
func (s *Store) bookBotStep(ctx context.Context, tx *sql.Tx, b *BotStepBooking, deliveryID string) error {
	if b == nil {
		return nil
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE step_runs SET bot_delivery_id = ? WHERE run_id = ? AND step_id = ?`), deliveryID, b.RunID, b.StepID)
	return wrote(res, err)
}

func (s *Store) insertBotMessage(ctx context.Context, tx *sql.Tx, m *BotMessage, t *BotThread, now time.Time) error {
	m.ID = "m_" + strings.ToLower(NewID())
	m.BotID, m.ThreadID, m.CreatedAt = t.BotID, t.ID, now
	if m.Attachments == "" {
		m.Attachments = "[]"
	}
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO bot_messages (`+botMessageCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
		m.ID, m.BotID, m.ThreadID, m.Role, m.Body, m.Attachments, m.ReplyTo, m.OriginKind, m.OriginRef, m.Actor, ts(now))
	return err
}

// ListBotMessages returns a thread's last limit messages, oldest first
// (limit <= 0 is all of them).
func (s *Store) ListBotMessages(ctx context.Context, threadID string, limit int) ([]*BotMessage, error) {
	q := `SELECT ` + botMessageCols + ` FROM bot_messages WHERE thread_id = ? ORDER BY created_at DESC, id DESC`
	args := []any{threadID}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.query(ctx, q, args...)
	out, err := scanRows(rows, err, scanBotMessage)
	slices.Reverse(out)
	return out, err
}

// GetBotMessage fetches a message.
func (s *Store) GetBotMessage(ctx context.Context, id string) (*BotMessage, error) {
	m, err := scanBotMessage(s.queryRow(ctx, `SELECT `+botMessageCols+` FROM bot_messages WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// GetBotMessages returns the messages with ids, by id; unknown ids are
// left out.
func (s *Store) GetBotMessages(ctx context.Context, ids []string) (map[string]*BotMessage, error) {
	out := map[string]*BotMessage{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.query(ctx, `SELECT `+botMessageCols+` FROM bot_messages WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	msgs, err := scanRows(rows, err, scanBotMessage)
	for _, m := range msgs {
		out[m.ID] = m
	}
	return out, err
}

// GetBotDelivery fetches a delivery.
func (s *Store) GetBotDelivery(ctx context.Context, id string) (*BotDelivery, error) {
	d, err := scanBotDelivery(s.queryRow(ctx, `SELECT `+botDeliveryCols+` FROM bot_deliveries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

// BotDeliveryFilter selects deliveries; empty fields match all.
type BotDeliveryFilter struct {
	BotID    string
	ThreadID string
	TurnID   string
	Statuses []string
	// OriginKinds selects deliveries whose message has one of these
	// origin kinds (person, bot, workflow).
	OriginKinds []string
	// Limit caps the result (newest first); <= 0 is no cap.
	Limit int
}

// ListBotDeliveries returns the deliveries f selects, newest first.
func (s *Store) ListBotDeliveries(ctx context.Context, f BotDeliveryFilter) ([]*BotDelivery, error) {
	var where []string
	var args []any
	for _, c := range []struct{ col, v string }{{"bot_id", f.BotID}, {"thread_id", f.ThreadID}, {"turn_id", f.TurnID}} {
		if c.v != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	if len(f.Statuses) > 0 {
		where = append(where, "status IN ("+placeholders(len(f.Statuses))+")")
		for _, st := range f.Statuses {
			args = append(args, st)
		}
	}
	if len(f.OriginKinds) > 0 {
		where = append(where, `EXISTS (SELECT 1 FROM bot_messages m WHERE m.id = bot_deliveries.message_id AND m.origin_kind IN (`+
			placeholders(len(f.OriginKinds))+`))`)
		for _, k := range f.OriginKinds {
			args = append(args, k)
		}
	}
	q := `SELECT ` + botDeliveryCols + ` FROM bot_deliveries`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY created_at DESC, id DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := s.query(ctx, q, args...)
	return scanRows(rows, err, scanBotDelivery)
}

// BotClaimLimits bound one claim.
type BotClaimLimits struct {
	// MaxThreads caps the threads of the bot with a turn at once.
	MaxThreads int
	// MaxMerge caps the deliveries merged into one turn, and MaxBytes
	// their bodies' total size; the oldest one is always taken.
	MaxMerge int
	MaxBytes int
}

// BotTurnClaim is a turn claimed for a thread: its deliveries, oldest
// first, with their messages, now starting under one turn id (the first
// delivery's id). A delivery a person handed back brings its resume
// message instead of the one it first delivered.
type BotTurnClaim struct {
	TurnID     string
	Thread     *BotThread
	Deliveries []*BotDelivery
	Messages   []*BotMessage
}

// ClaimBotTurn claims a bot's next turn, or returns nil when there is
// none: a paused or archived bot claims nothing, and neither does one
// whose threads already run lim.MaxThreads turns. The oldest queued
// delivery of an open thread without a turn is taken, together with the
// thread's other queued deliveries of the same origin, and they move to
// starting by compare-and-set in one transaction, so a cancel cannot be
// overtaken. Only the bot's own inbox loop claims its deliveries.
func (s *Store) ClaimBotTurn(ctx context.Context, botID string, lim BotClaimLimits) (*BotTurnClaim, error) {
	var out *BotTurnClaim
	err := s.tx(ctx, func(tx *sql.Tx) error {
		out = nil
		var busy int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(DISTINCT thread_id) FROM bot_deliveries WHERE bot_id = ? AND status IN (?, ?)`),
			botID, DeliveryStarting, DeliveryRunning).Scan(&busy); err != nil {
			return err
		}
		if busy >= max(lim.MaxThreads, 1) {
			return nil
		}
		var t BotThread
		var created, active, originKind, originRef string
		switch err := tx.QueryRowContext(ctx, s.rebind(`SELECT `+prefixed("t", botThreadCols)+`, m.origin_kind, m.origin_ref
			FROM bot_deliveries d JOIN bot_messages m ON m.id = `+promptMessage+` JOIN bot_threads t ON t.id = d.thread_id JOIN bots b ON b.id = d.bot_id
			WHERE d.bot_id = ? AND d.status = ? AND t.status = ? AND b.status = ?
			  AND NOT EXISTS (SELECT 1 FROM bot_deliveries r WHERE r.thread_id = d.thread_id AND r.status IN (?, ?))
			ORDER BY d.created_at, d.id LIMIT 1`), botID, DeliveryQueued, BotThreadOpen, BotActive, DeliveryStarting, DeliveryRunning).Scan(
			append(botThreadDest(&t, &created, &active), &originKind, &originRef)...); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		t.CreatedAt, t.LastActivityAt = parseTS(created), parseTS(active)
		claim, err := s.claimMerge(ctx, tx, t.ID, originKind, originRef, lim)
		if err != nil {
			return err
		}
		claim.Thread = &t
		out = claim
		return nil
	})
	return out, err
}

// claimMerge moves a thread's queued deliveries of one origin to starting,
// oldest first, within lim. It returns ErrConflict when one of them
// changed since the claim read it.
func (s *Store) claimMerge(ctx context.Context, tx *sql.Tx, threadID, originKind, originRef string, lim BotClaimLimits) (*BotTurnClaim, error) {
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT `+prefixed("d", botDeliveryCols)+`, `+prefixed("m", botMessageCols)+`
		FROM bot_deliveries d JOIN bot_messages m ON m.id = `+promptMessage+`
		WHERE d.thread_id = ? AND d.status = ? AND m.origin_kind = ? AND m.origin_ref = ?
		ORDER BY d.created_at, d.id LIMIT ?`), threadID, DeliveryQueued, originKind, originRef, max(lim.MaxMerge, 1))
	pairs, err := scanRows(rows, err, scanDeliveryMessage)
	if err != nil {
		return nil, err
	}
	claim := &BotTurnClaim{}
	size, seen := 0, map[string]bool{}
	for _, p := range pairs {
		if seen[p.m.ID] {
			// Deliveries resumed together share their resume message.
			claim.Deliveries = append(claim.Deliveries, p.d)
			continue
		}
		if len(claim.Deliveries) > 0 && lim.MaxBytes > 0 && size+len(p.m.Body) > lim.MaxBytes {
			break
		}
		size += len(p.m.Body)
		seen[p.m.ID] = true
		claim.Deliveries = append(claim.Deliveries, p.d)
		claim.Messages = append(claim.Messages, p.m)
	}
	if len(claim.Deliveries) == 0 {
		return nil, ErrConflict // cancelled since the claim read it
	}
	now := Now()
	claim.TurnID = claim.Deliveries[0].ID
	args := []any{DeliveryStarting, ts(now), claim.TurnID}
	for _, d := range claim.Deliveries {
		args = append(args, d.ID)
	}
	args = append(args, DeliveryQueued)
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, claimed_at = ?, turn_id = ?
		WHERE id IN (`+placeholders(len(claim.Deliveries))+`) AND status = ?`), args...)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || int(n) != len(claim.Deliveries) {
		if err == nil {
			err = ErrConflict
		}
		return nil, err
	}
	for _, d := range claim.Deliveries {
		d.Status, d.ClaimedAt, d.TurnID = DeliveryStarting, &now, claim.TurnID
	}
	return claim, nil
}

// StartBotTurn moves a claimed turn's deliveries from starting to running:
// its CLI is about to run.
func (s *Store) StartBotTurn(ctx context.Context, turnID string) error {
	_, err := s.exec(ctx, `UPDATE bot_deliveries SET status = ?, started_at = ? WHERE turn_id = ? AND status = ?`,
		DeliveryRunning, ts(Now()), turnID, DeliveryStarting)
	return err
}

// BotTurnEnd is how a turn ended.
type BotTurnEnd struct {
	TurnID   string
	ThreadID string
	Status   string
	Error    string
	// ConversationID, when set, is the thread's CLI conversation from now.
	ConversationID string
	// Reply, when set, is stored in the thread as the bot's reply (with
	// its BotID and ReplyTo set by the caller) and linked from every
	// delivery of the turn.
	Reply *BotMessage
}

// FinishBotTurn records how a turn ended, in one transaction: the reply,
// the deliveries still starting or running, the thread's conversation and
// activity, and an answer to each caller of a delegated delivery among
// them. A turn that ended with a handoff open (ADR 0056) parks its
// deliveries as waiting instead, answering nobody; one handed back before
// it ended is queued again at once with the resume message, and one whose
// handoff a person cancelled is cancelled. It returns ErrConflict, storing
// nothing, when no delivery of the turn was still active.
func (s *Store) FinishBotTurn(ctx context.Context, e BotTurnEnd) error {
	now := Now()
	return s.tx(ctx, func(tx *sql.Tx) error {
		var handoff *TakeoverRow
		if e.Status == DeliveryCompleted || e.Status == DeliveryFailed {
			var err error
			if handoff, err = s.turnHandoff(ctx, tx, e.TurnID); err != nil {
				return err
			}
			if handoff != nil && handoff.Status == TakeoverEnded && handoff.Outcome != TakeoverReturned {
				e.Status, e.Error, handoff = DeliveryCancelled, handoffEnded(handoff.Outcome), nil
			}
		}
		replyID, answer := "", botAnswer{status: e.Status, err: e.Error}
		if e.Reply != nil {
			e.Reply.Role = BotMessageReply
			if err := s.insertBotMessage(ctx, tx, e.Reply, &BotThread{ID: e.ThreadID, BotID: e.Reply.BotID}, now); err != nil {
				return err
			}
			replyID, answer.reply = e.Reply.ID, e.Reply.Body
		}
		if handoff != nil {
			if err := s.parkTurn(ctx, tx, e.TurnID, replyID); err != nil {
				return err
			}
			if err := s.turnThread(ctx, tx, e, now); err != nil {
				return err
			}
			if handoff.Status == TakeoverEnded { // handed back while the turn ran
				_, err := s.resumeTurn(ctx, tx, e.TurnID, handoff.Actor, now)
				return err
			}
			return nil
		}
		ended, err := s.ending(ctx, tx, `d.turn_id = ? AND d.status IN (?, ?)`, e.TurnID, DeliveryStarting, DeliveryRunning)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, reply_message_id = ?, finished_at = ?
			WHERE turn_id = ? AND status IN (?, ?)`), e.Status, e.Error, replyID, ts(now), e.TurnID, DeliveryStarting, DeliveryRunning)
		if err := wrote(res, err); err != nil {
			if errors.Is(err, ErrNotFound) {
				err = ErrConflict
			}
			return err
		}
		if err := s.turnThread(ctx, tx, e, now); err != nil {
			return err
		}
		if err := s.answerCallers(ctx, tx, ended, answer, now); err != nil {
			return err
		}
		return s.endHandoffs(ctx, tx, TakeoverCancelled, now)
	})
}

// turnThread records a turn's end on its thread: the activity, and the
// CLI conversation when the turn named one.
func (s *Store) turnThread(ctx context.Context, tx *sql.Tx, e BotTurnEnd, now time.Time) error {
	q, args := `UPDATE bot_threads SET last_activity_at = ?`, []any{ts(now)}
	if e.ConversationID != "" {
		q += `, conversation_id = ?`
		args = append(args, e.ConversationID)
	}
	_, err := tx.ExecContext(ctx, s.rebind(q+` WHERE id = ?`), append(args, e.ThreadID)...)
	return err
}

// LastBotTurnEnding returns the last delivery of a thread that a turn
// ended, or ErrNotFound when no turn of it has ended.
func (s *Store) LastBotTurnEnding(ctx context.Context, threadID string) (*BotDelivery, error) {
	d, err := scanBotDelivery(s.queryRow(ctx, `SELECT `+botDeliveryCols+` FROM bot_deliveries
		WHERE thread_id = ? AND claimed_at IS NOT NULL AND finished_at IS NOT NULL
		ORDER BY finished_at DESC, id DESC LIMIT 1`, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

// CancelQueuedBotDelivery moves a queued delivery to cancelled, answering
// its caller when it was delegated. A delivery in another status is
// ErrConflict; a missing one ErrNotFound.
func (s *Store) CancelQueuedBotDelivery(ctx context.Context, id, reason string) error {
	now := Now()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		ended, err := s.ending(ctx, tx, `d.id = ? AND d.status = ?`, id, DeliveryQueued)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, finished_at = ? WHERE id = ? AND status = ?`),
			DeliveryCancelled, reason, ts(now), id, DeliveryQueued)
		if err := wrote(res, err); err != nil {
			return err
		}
		return s.answerCallers(ctx, tx, ended, botAnswer{status: DeliveryCancelled, err: reason}, now)
	})
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.GetBotDelivery(ctx, id); gerr != nil {
			return gerr
		}
		return ErrConflict
	}
	return err
}

// InterruptBotDeliveries marks every starting or running delivery
// interrupted, answering the callers of delegated ones: run at startup,
// when no turn can still be running.
func (s *Store) InterruptBotDeliveries(ctx context.Context, reason string) (int, error) {
	now, n := Now(), int64(0)
	err := s.tx(ctx, func(tx *sql.Tx) error {
		ended, err := s.ending(ctx, tx, `d.status IN (?, ?)`, DeliveryStarting, DeliveryRunning)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, finished_at = ? WHERE status IN (?, ?)`),
			DeliveryInterrupted, reason, ts(now), DeliveryStarting, DeliveryRunning)
		if err != nil {
			return err
		}
		if n, err = res.RowsAffected(); err != nil {
			return err
		}
		if err := s.answerCallers(ctx, tx, ended, botAnswer{status: DeliveryInterrupted, err: reason}, now); err != nil {
			return err
		}
		return s.endHandoffs(ctx, tx, TakeoverCancelled, now)
	})
	return int(n), err
}

// CloseBotThread closes an open task thread and cancels its queued
// deliveries and those waiting for a person, answering the callers of
// delegated ones and ending their handoffs, in one transaction. The main thread never closes: closing
// it, or a closed thread, is ErrConflict.
func (s *Store) CloseBotThread(ctx context.Context, id, reason string) error {
	now := Now()
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_threads SET status = ?, last_activity_at = ? WHERE id = ? AND kind = ? AND status = ?`),
			BotThreadClosed, ts(now), id, BotThreadTask, BotThreadOpen)
		if err := wrote(res, err); err != nil {
			if errors.Is(err, ErrNotFound) {
				var one int
				if tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM bot_threads WHERE id = ?`), id).Scan(&one) == nil {
					err = ErrConflict // the main thread, or closed already
				}
			}
			return err
		}
		ended, err := s.ending(ctx, tx, `d.thread_id = ? AND d.status IN (?, ?)`, id, DeliveryQueued, DeliveryWaiting)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET status = ?, error = ?, finished_at = ? WHERE thread_id = ? AND status IN (?, ?)`),
			DeliveryCancelled, reason, ts(now), id, DeliveryQueued, DeliveryWaiting); err != nil {
			return err
		}
		if err := s.answerCallers(ctx, tx, ended, botAnswer{status: DeliveryCancelled, err: reason}, now); err != nil {
			return err
		}
		return s.endHandoffs(ctx, tx, TakeoverCancelled, now)
	})
}

// CloseIdleBotThreads closes open task threads with no activity since
// before and no delivery queued, running or waiting, returning how many
// it closed.
func (s *Store) CloseIdleBotThreads(ctx context.Context, before time.Time) (int, error) {
	res, err := s.exec(ctx, `UPDATE bot_threads SET status = ? WHERE kind = ? AND status = ? AND last_activity_at < ?
		AND NOT EXISTS (SELECT 1 FROM bot_deliveries d WHERE d.thread_id = bot_threads.id AND d.status IN (?, ?, ?, ?))`,
		BotThreadClosed, BotThreadTask, BotThreadOpen, ts(before), DeliveryQueued, DeliveryStarting, DeliveryRunning, DeliveryWaiting)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// BotsWithQueuedDeliveries returns the ids of bots with a queued delivery.
func (s *Store) BotsWithQueuedDeliveries(ctx context.Context) ([]string, error) {
	rows, err := s.query(ctx, `SELECT DISTINCT bot_id FROM bot_deliveries WHERE status = ? ORDER BY bot_id`, DeliveryQueued)
	return scanRows(rows, err, func(sc scanner) (string, error) {
		var id string
		return id, sc.Scan(&id)
	})
}

func botThreadDest(t *BotThread, created, active *string) []any {
	return []any{&t.ID, &t.BotID, &t.Kind, &t.Title, &t.Key, &t.OpenedByKind, &t.OpenedByRef, &t.ConversationID, &t.Status, created, active}
}

func scanBotThread(sc scanner) (*BotThread, error) {
	var t BotThread
	var created, active string
	if err := sc.Scan(botThreadDest(&t, &created, &active)...); err != nil {
		return nil, err
	}
	t.CreatedAt, t.LastActivityAt = parseTS(created), parseTS(active)
	return &t, nil
}

func botMessageDest(m *BotMessage, created *string) []any {
	return []any{&m.ID, &m.BotID, &m.ThreadID, &m.Role, &m.Body, &m.Attachments, &m.ReplyTo, &m.OriginKind, &m.OriginRef, &m.Actor, created}
}

func scanBotMessage(sc scanner) (*BotMessage, error) {
	var m BotMessage
	var created string
	if err := sc.Scan(botMessageDest(&m, &created)...); err != nil {
		return nil, err
	}
	m.CreatedAt = parseTS(created)
	return &m, nil
}

type deliveryTimes struct {
	created                    string
	claimed, started, finished sql.NullString
}

func botDeliveryDest(d *BotDelivery, t *deliveryTimes) []any {
	return []any{&d.ID, &d.MessageID, &d.BotID, &d.ThreadID, &d.Status, &d.Error, &d.ReplyMessageID, &d.TurnID,
		&d.ParentDeliveryID, &d.RootDeliveryID, &d.Depth, &t.created, &t.claimed, &t.started, &t.finished, &d.ResumeMessageID}
}

func (t *deliveryTimes) fill(d *BotDelivery) {
	d.CreatedAt = parseTS(t.created)
	d.ClaimedAt, d.StartedAt, d.FinishedAt = parseTSPtr(t.claimed), parseTSPtr(t.started), parseTSPtr(t.finished)
}

func scanBotDelivery(sc scanner) (*BotDelivery, error) {
	var d BotDelivery
	var t deliveryTimes
	if err := sc.Scan(botDeliveryDest(&d, &t)...); err != nil {
		return nil, err
	}
	t.fill(&d)
	return &d, nil
}

// deliveryMessage is a delivery read with its message.
type deliveryMessage struct {
	d *BotDelivery
	m *BotMessage
}

func scanDeliveryMessage(sc scanner) (deliveryMessage, error) {
	var d BotDelivery
	var m BotMessage
	var t deliveryTimes
	var created string
	if err := sc.Scan(append(botDeliveryDest(&d, &t), botMessageDest(&m, &created)...)...); err != nil {
		return deliveryMessage{}, err
	}
	t.fill(&d)
	m.CreatedAt = parseTS(created)
	return deliveryMessage{&d, &m}, nil
}
