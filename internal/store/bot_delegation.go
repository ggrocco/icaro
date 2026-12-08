package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Delegation between bots (ADR 0052). A bot's send_message posts a
// message with origin bot:<caller>, linked to the caller's delivery that
// sent it. When the delivery it made ends, however it ends, its end is
// posted back to the thread of that caller's delivery as a new message,
// in the transaction that ended it, so no chain waits on an answer that
// never comes.

// ErrBotRootBudget means a post would exceed the deliveries its chain may
// make (bots.max_deliveries_per_root).
var ErrBotRootBudget = errors.New("the delegation chain's budget of deliveries is spent")

// originBot is the origin kind of another bot's text (origin.Bot).
const originBot = "bot"

// delegated is a delegated delivery about to end, with the caller's
// delivery that sent it.
type delegated struct {
	id, messageID, root string
	depth               int
	callee, calleeName  string
	parentID            string
	parentThread        string
	caller              string
}

// ending is called in the transaction that ends the deliveries where
// selects (a condition on d), before they end. It wakes the parked runs
// whose bot steps wait on one of them, as a child run's end wakes its
// caller (ADRs 0038, 0052), and returns the delegated ones, whose
// callers the same transaction answers.
func (s *Store) ending(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]delegated, error) {
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET wake_at = ? WHERE status = ? AND id IN (
		SELECT sr.run_id FROM step_runs sr JOIN bot_deliveries d ON d.id = sr.bot_delivery_id WHERE `+where+`)`),
		append([]any{ts(Now()), RunWaiting}, args...)...); err != nil {
		return nil, err
	}
	return s.delegatedIn(ctx, tx, where, args...)
}

// delegatedIn returns the delegated deliveries among those where selects
// (a condition on d), oldest first, with the callers' deliveries that
// sent them. A delegated message is another bot's send_message: origin
// bot, a parent delivery of that bot, and no reply_to (an answer posted
// back has one, and is never answered in turn). Call it in the
// transaction that ends them, before they end.
func (s *Store) delegatedIn(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]delegated, error) {
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT d.id, d.message_id, d.root_delivery_id, d.depth, d.bot_id, b.name, p.id, p.thread_id, p.bot_id
		FROM bot_deliveries d
		JOIN bot_messages m ON m.id = d.message_id
		JOIN bots b ON b.id = d.bot_id
		JOIN bot_deliveries p ON p.id = d.parent_delivery_id
		WHERE `+where+` AND m.origin_kind = ? AND m.reply_to = '' AND p.bot_id = m.origin_ref
		ORDER BY d.created_at, d.id`), append(args, originBot)...)
	return scanRows(rows, err, func(sc scanner) (delegated, error) {
		var x delegated
		err := sc.Scan(&x.id, &x.messageID, &x.root, &x.depth, &x.callee, &x.calleeName, &x.parentID, &x.parentThread, &x.caller)
		return x, err
	})
}

// botAnswer is how a set of delegated deliveries ended.
type botAnswer struct {
	status, err string
	// reply is the callee's reply text, when its turn left one.
	reply string
}

// answerCallers posts the end of each delegated delivery in ended to the
// thread of the caller's delivery that sent it, in tx. Deliveries of one
// callee that came from the same thread of the caller (merged into one
// turn) get one answer, which replies to the newest of their messages. The answer is
// the callee's reply when its turn completed with one; otherwise it says
// how the delivery ended. Its delivery is a child of the newest one in
// the same chain and at the same depth: an answer does not deepen a
// chain, and it is posted whatever the chain's budget, though it counts
// against it. A caller's thread that has closed takes no answer, and an
// archived caller gets none.
func (s *Store) answerCallers(ctx context.Context, tx *sql.Tx, ended []delegated, a botAnswer, now time.Time) error {
	type key struct{ callee, thread string }
	var order []key
	groups := map[key][]delegated{}
	for _, d := range ended {
		k := key{d.callee, d.parentThread}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], d)
	}
	for _, k := range order {
		last, thread := groups[k][len(groups[k])-1], k.thread
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_threads SET last_activity_at = ? WHERE id = ? AND status = ?
			AND EXISTS (SELECT 1 FROM bots b WHERE b.id = bot_threads.bot_id AND b.status <> ?)`), ts(now), thread, BotThreadOpen, BotArchived)
		if err := wrote(res, err); errors.Is(err, ErrNotFound) {
			continue // closed, or its bot archived: nobody waits there
		} else if err != nil {
			return err
		}
		m := &BotMessage{Role: BotMessageIn, Body: answerText(last.calleeName, last.id, a), ReplyTo: last.messageID,
			OriginKind: originBot, OriginRef: last.callee, Actor: last.calleeName}
		if err := s.insertBotMessage(ctx, tx, m, &BotThread{ID: thread, BotID: last.caller}, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO bot_deliveries (id, message_id, bot_id, thread_id, status, parent_delivery_id, root_delivery_id, depth, created_at)
			VALUES (?,?,?,?,?,?,?,?,?)`), NewBotDeliveryID(), m.ID, last.caller, thread, DeliveryQueued, last.id, last.root, last.depth, ts(now)); err != nil {
			return err
		}
	}
	return nil
}

// answerText is the body of an answer to a caller: the callee's reply,
// or what became of the delivery.
func answerText(callee, delivery string, a botAnswer) string {
	if a.status == DeliveryCompleted && strings.TrimSpace(a.reply) != "" {
		return a.reply
	}
	msg := fmt.Sprintf("Bot %s did not answer: its delivery %s ended %s.", callee, delivery, a.status)
	if a.err != "" {
		msg = fmt.Sprintf("Bot %s did not answer: its delivery %s ended %s: %s", callee, delivery, a.status, a.err)
	}
	return msg
}

// NewBotDeliveryID returns a new delivery id, for a post that must know
// its delivery's id before it is stored.
func NewBotDeliveryID() string { return "d_" + strings.ToLower(NewID()) }

// rootBudget checks, in tx, that the chain of root may make one more
// delivery under limit. It locks the root's row first, so concurrent
// posts to one chain count one after another on Postgres too.
func (s *Store) rootBudget(ctx context.Context, tx *sql.Tx, root string, limit int) error {
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE bot_deliveries SET depth = depth WHERE id = ?`), root)
	if err := wrote(res, err); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: the chain's first delivery %s is gone", ErrNotFound, root)
		}
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM bot_deliveries WHERE root_delivery_id = ?`), root).Scan(&n); err != nil {
		return err
	}
	if n >= limit {
		return ErrBotRootBudget
	}
	return nil
}
