package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// inboxClock steps the store's clock one second per call, so rows sort by
// their creation order.
func inboxClock(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	n := 0
	Now = func() time.Time { n++; return t0.Add(time.Duration(n) * time.Second) }
	t.Cleanup(func() { Now = time.Now })
}

func post(t *testing.T, s *Store, th *BotThread, body, originKind, originRef string) *BotDelivery {
	t.Helper()
	d := &BotDelivery{}
	m := &BotMessage{Role: BotMessageIn, Body: body, OriginKind: originKind, OriginRef: originRef, Actor: "ana"}
	if th.BotID == "" {
		t.Fatal("thread without a bot")
	}
	m.BotID = th.BotID
	if err := s.PostBotMessage(context.Background(), BotPost{Thread: th, Message: m, Delivery: d}); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestBotInbox(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		inboxClock(t)
		b := &BotRow{Name: "billing", Profile: "claude"}
		if err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		main, err := s.MainBotThread(ctx, b.ID)
		if err != nil || main.Kind != BotThreadMain || main.Status != BotThreadOpen || !strings.HasPrefix(main.ID, "t_") || main.Title != "Main" {
			t.Fatalf("a bot is created with its main thread: %+v %v", main, err)
		}
		if _, err := s.MainBotThread(ctx, "b_none"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing main thread: %v", err)
		}

		// Posting to the main thread queues a delivery that is its own root.
		d1 := post(t, s, main, "first", "person", "")
		if !strings.HasPrefix(d1.ID, "d_") || d1.Status != DeliveryQueued || d1.RootDeliveryID != d1.ID || d1.ThreadID != main.ID {
			t.Fatalf("delivery: %+v", d1)
		}
		d2 := post(t, s, main, "second", "person", "")
		d3 := post(t, s, main, "from a bot", "bot", "b_other")
		d4 := post(t, s, main, "third", "person", "")

		// A new task thread is opened with its first message.
		task := &BotThread{BotID: b.ID, Kind: BotThreadTask, Title: "Invoices", Key: "wf/invoices", OpenedByKind: "person", OpenedByRef: "ana"}
		d5 := post(t, s, task, "task work", "person", "")
		if task.ID == "" || d5.ThreadID != task.ID {
			t.Fatalf("new thread: %+v %+v", task, d5)
		}
		if got, err := s.OpenBotThreadByKey(ctx, b.ID, "wf/invoices"); err != nil || got.ID != task.ID {
			t.Fatalf("by key: %+v %v", got, err)
		}
		if _, err := s.OpenBotThreadByKey(ctx, b.ID, "wf/none"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing key: %v", err)
		}
		// A new thread with an open thread's key continues that thread.
		dup := &BotThread{BotID: b.ID, Kind: BotThreadTask, Key: "wf/invoices"}
		if d := post(t, s, dup, "more task work", "person", ""); dup.ID != task.ID || d.ThreadID != task.ID || dup.Title != "Invoices" {
			t.Fatalf("an open thread's key continues it: %+v %+v", dup, d)
		}
		other := &BotRow{Name: "support", Profile: "claude"}
		if err := s.CreateBot(ctx, other); err != nil {
			t.Fatal(err)
		}
		foreign := &BotThread{ID: main.ID, BotID: other.ID}
		if err := s.PostBotMessage(ctx, BotPost{Thread: foreign, Message: &BotMessage{BotID: other.ID, Role: BotMessageIn, Body: "x", OriginKind: "person"}, Delivery: &BotDelivery{}}); !errors.Is(err, ErrConflict) {
			t.Fatalf("another bot's thread: %v", err)
		}
		threads, err := s.ListBotThreads(ctx, b.ID, false)
		if err != nil || len(threads) != 2 || threads[0].ID != main.ID || threads[1].ID != task.ID {
			t.Fatalf("threads, main first: %+v %v", threads, err)
		}

		// One claim takes the oldest delivery with the thread's queued
		// deliveries of the same origin, and nothing of another origin.
		lim := BotClaimLimits{MaxThreads: 2, MaxMerge: 10, MaxBytes: 1 << 20}
		c1, err := s.ClaimBotTurn(ctx, b.ID, lim)
		if err != nil || c1 == nil {
			t.Fatalf("claim: %v", err)
		}
		if c1.TurnID != d1.ID || c1.Thread.ID != main.ID || len(c1.Deliveries) != 3 ||
			c1.Deliveries[1].ID != d2.ID || c1.Deliveries[2].ID != d4.ID || c1.Messages[2].Body != "third" {
			t.Fatalf("merged claim: %+v", c1)
		}
		for _, d := range c1.Deliveries {
			if d.Status != DeliveryStarting || d.TurnID != d1.ID || d.ClaimedAt == nil {
				t.Fatalf("claimed delivery: %+v", d)
			}
		}
		// The main thread has a turn, so the next claim is the task thread's.
		c2, err := s.ClaimBotTurn(ctx, b.ID, lim)
		if err != nil || c2 == nil || c2.TurnID != d5.ID || c2.Thread.ID != task.ID || len(c2.Deliveries) != 2 {
			t.Fatalf("second thread: %+v %v", c2, err)
		}
		// Both threads run a turn: the bot's limit holds.
		if c, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{MaxThreads: 3}); err != nil || c != nil {
			t.Fatalf("one turn per thread: %+v %v", c, err)
		}
		if err := s.CancelQueuedBotDelivery(ctx, d1.ID, "x"); !errors.Is(err, ErrConflict) {
			t.Fatalf("a starting delivery is not cancelled as queued: %v", err)
		}
		if err := s.CancelQueuedBotDelivery(ctx, "d_none", "x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing delivery: %v", err)
		}

		// The turn starts and ends with a reply and a conversation.
		if err := s.StartBotTurn(ctx, c1.TurnID); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetBotDelivery(ctx, d4.ID); got.Status != DeliveryRunning || got.StartedAt == nil {
			t.Fatalf("running: %+v", got)
		}
		if _, err := s.LastBotTurnEnding(ctx, main.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("no ending yet: %v", err)
		}
		reply := &BotMessage{BotID: b.ID, Body: "done", ReplyTo: d1.MessageID, OriginKind: "bot", OriginRef: b.ID, Actor: "billing"}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c1.TurnID, ThreadID: main.ID, Status: DeliveryCompleted, ConversationID: "conv-1", Reply: reply}); err != nil {
			t.Fatal(err)
		}
		if reply.ID == "" || reply.Role != BotMessageReply || reply.ReplyTo != d1.MessageID {
			t.Fatalf("reply: %+v", reply)
		}
		done, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{TurnID: c1.TurnID})
		if err != nil || len(done) != 3 {
			t.Fatalf("turn deliveries: %v %v", done, err)
		}
		for _, d := range done {
			if d.Status != DeliveryCompleted || d.ReplyMessageID != reply.ID || d.FinishedAt == nil {
				t.Fatalf("finished: %+v", d)
			}
		}
		if th, _ := s.GetBotThread(ctx, main.ID); th.ConversationID != "conv-1" {
			t.Fatalf("conversation: %+v", th)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c1.TurnID, ThreadID: main.ID, Status: DeliveryFailed, Reply: &BotMessage{BotID: b.ID, Body: "late"}}); !errors.Is(err, ErrConflict) {
			t.Fatalf("a turn ends once: %v", err)
		}
		msgs, err := s.ListBotMessages(ctx, main.ID, 0)
		if err != nil || len(msgs) != 5 || msgs[0].Body != "first" || msgs[4].ID != reply.ID {
			t.Fatalf("messages, oldest first, without the refused reply: %+v %v", msgs, err)
		}
		if last, err := s.ListBotMessages(ctx, main.ID, 2); err != nil || len(last) != 2 || last[0].ID != d4.MessageID || last[1].ID != reply.ID {
			t.Fatalf("last two: %+v %v", last, err)
		}
		if m, err := s.GetBotMessage(ctx, d3.MessageID); err != nil || m.OriginKind != "bot" || m.Attachments != "[]" {
			t.Fatalf("message: %+v %v", m, err)
		}
		if got, err := s.GetBotMessages(ctx, []string{d3.MessageID, reply.ID, "m_none"}); err != nil || len(got) != 2 || got[reply.ID].Body != "done" {
			t.Fatalf("messages by id: %+v %v", got, err)
		}
		if got, err := s.GetBotMessages(ctx, nil); err != nil || len(got) != 0 {
			t.Fatalf("no ids: %+v %v", got, err)
		}
		if _, err := s.GetBotMessage(ctx, "m_none"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing message: %v", err)
		}
		if end, err := s.LastBotTurnEnding(ctx, main.ID); err != nil || end.Status != DeliveryCompleted {
			t.Fatalf("ending: %+v %v", end, err)
		}

		// The bot's own delivery is next on main; a paused bot claims nothing.
		if err := s.SetBotStatus(ctx, b.ID, BotPaused, BotActive); err != nil {
			t.Fatal(err)
		}
		if c, err := s.ClaimBotTurn(ctx, b.ID, lim); err != nil || c != nil {
			t.Fatalf("paused: %+v %v", c, err)
		}
		if err := s.SetBotStatus(ctx, b.ID, BotActive, BotPaused); err != nil {
			t.Fatal(err)
		}
		if c, err := s.ClaimBotTurn(ctx, "b_none", lim); err != nil || c != nil {
			t.Fatalf("missing bot: %+v %v", c, err)
		}
		c3, err := s.ClaimBotTurn(ctx, b.ID, lim)
		if err != nil || c3 == nil || c3.TurnID != d3.ID || len(c3.Deliveries) != 1 {
			t.Fatalf("another origin's turn: %+v %v", c3, err)
		}

		// A restart interrupts what was claimed; the next turn sees it.
		n, err := s.InterruptBotDeliveries(ctx, "restarted")
		if err != nil || n != 3 {
			t.Fatalf("interrupted %d: %v", n, err)
		}
		if end, err := s.LastBotTurnEnding(ctx, main.ID); err != nil || end.Status != DeliveryInterrupted || end.Error != "restarted" {
			t.Fatalf("interrupted ending: %+v %v", end, err)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c3.TurnID, ThreadID: main.ID, Status: DeliveryCompleted}); !errors.Is(err, ErrConflict) {
			t.Fatalf("an interrupted turn does not end again: %v", err)
		}

		// Cancelling a queued delivery, and the bytes limit.
		q1 := post(t, s, main, strings.Repeat("a", 10), "person", "")
		q2 := post(t, s, main, strings.Repeat("b", 10), "person", "")
		q3 := post(t, s, main, "c", "person", "")
		if err := s.CancelQueuedBotDelivery(ctx, q3.ID, "cancelled by ana"); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetBotDelivery(ctx, q3.ID); got.Status != DeliveryCancelled || got.Error != "cancelled by ana" || got.FinishedAt == nil {
			t.Fatalf("cancelled: %+v", got)
		}
		if _, err := s.GetBotDelivery(ctx, "d_none"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing delivery: %v", err)
		}
		bots, err := s.BotsWithQueuedDeliveries(ctx)
		if err != nil || len(bots) != 1 || bots[0] != b.ID {
			t.Fatalf("bots with work: %v %v", bots, err)
		}
		c4, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{MaxThreads: 1, MaxMerge: 10, MaxBytes: 15})
		if err != nil || c4 == nil || len(c4.Deliveries) != 1 || c4.TurnID != q1.ID {
			t.Fatalf("bytes limit: %+v %v", c4, err)
		}
		if c, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{MaxThreads: 1}); err != nil || c != nil {
			t.Fatalf("thread limit: %+v %v", c, err)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c4.TurnID, ThreadID: main.ID, Status: DeliveryFailed, Error: "boom"}); err != nil {
			t.Fatal(err)
		}
		if c, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{MaxThreads: 1, MaxMerge: 1}); err != nil || c == nil || c.TurnID != q2.ID {
			t.Fatalf("merge limit: %+v %v", c, err)
		}
		queued, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{BotID: b.ID, Statuses: []string{DeliveryQueued, DeliveryCancelled}, Limit: 5})
		if err != nil || len(queued) != 1 || queued[0].ID != q3.ID {
			t.Fatalf("filtered deliveries: %+v %v", queued, err)
		}
		if all, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{ThreadID: task.ID}); err != nil || len(all) != 2 {
			t.Fatalf("thread deliveries: %+v %v", all, err)
		}

		// Closing: never the main thread; a task thread's queued work is
		// cancelled with it, and a closed thread takes no message.
		if err := s.CloseBotThread(ctx, main.ID, "x"); !errors.Is(err, ErrConflict) {
			t.Fatalf("main never closes: %v", err)
		}
		if err := s.CloseBotThread(ctx, "t_none", "x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing thread: %v", err)
		}
		tq := post(t, s, task, "more", "person", "")
		if err := s.CloseBotThread(ctx, task.ID, "the thread was closed"); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetBotDelivery(ctx, tq.ID); got.Status != DeliveryCancelled || got.Error != "the thread was closed" {
			t.Fatalf("closing cancels queued work: %+v", got)
		}
		if err := s.CloseBotThread(ctx, task.ID, "x"); !errors.Is(err, ErrConflict) {
			t.Fatalf("closed twice: %v", err)
		}
		if err := s.PostBotMessage(ctx, BotPost{Thread: task, Message: &BotMessage{BotID: b.ID, Role: BotMessageIn, Body: "x", OriginKind: "person"}, Delivery: &BotDelivery{}}); !errors.Is(err, ErrConflict) {
			t.Fatalf("a closed thread takes no message: %v", err)
		}
		if open, _ := s.ListBotThreads(ctx, b.ID, false); len(open) != 1 {
			t.Fatalf("open threads: %+v", open)
		}
		if all, _ := s.ListBotThreads(ctx, b.ID, true); len(all) != 2 {
			t.Fatalf("all threads: %+v", all)
		}
		if _, err := s.GetBotThread(ctx, "t_none"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing thread: %v", err)
		}
		// A closed thread's key is free again.
		again := &BotThread{BotID: b.ID, Kind: BotThreadTask, Key: "wf/invoices"}
		post(t, s, again, "again", "workflow", "r1/step")

		// Deleting the bot deletes its inbox.
		if err := s.DeleteBot(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetBotThread(ctx, main.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("thread left behind: %v", err)
		}
		if left, _ := s.ListBotDeliveries(ctx, BotDeliveryFilter{BotID: b.ID}); len(left) != 0 {
			t.Fatalf("deliveries left behind: %+v", left)
		}
		if err := s.DeleteBot(ctx, b.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted twice: %v", err)
		}
	})
}

func TestCloseIdleBotThreads(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		inboxClock(t)
		b := &BotRow{Name: "billing", Profile: "claude"}
		if err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		idle := &BotThread{BotID: b.ID, Kind: BotThreadTask}
		d := post(t, s, idle, "x", "person", "")
		busy := &BotThread{BotID: b.ID, Kind: BotThreadTask}
		post(t, s, busy, "y", "person", "")
		// The idle thread's work is done; the busy one's is still queued.
		if err := s.CancelQueuedBotDelivery(ctx, d.ID, "x"); err != nil {
			t.Fatal(err)
		}
		n, err := s.CloseIdleBotThreads(ctx, Now().Add(time.Hour))
		if err != nil || n != 1 {
			t.Fatalf("closed %d: %v", n, err)
		}
		if th, _ := s.GetBotThread(ctx, idle.ID); th.Status != BotThreadClosed {
			t.Fatalf("idle thread: %+v", th)
		}
		if th, _ := s.GetBotThread(ctx, busy.ID); th.Status != BotThreadOpen {
			t.Fatalf("busy thread: %+v", th)
		}
		if main, _ := s.MainBotThread(ctx, b.ID); main.Status != BotThreadOpen {
			t.Fatalf("main thread: %+v", main)
		}
	})
}

// TestBotInboxFailures injects a failure at each write the inbox makes:
// every one surfaces, and a failed transaction leaves nothing behind.
func TestBotInboxFailures(t *testing.T) {
	ctx := context.Background()
	s := sqliteStore(t)
	injected := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "injected failure") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	undo := failOn(t, s, "INSERT", "bots")
	injected("create bot", s.CreateBot(ctx, &BotRow{Name: "x", Profile: "claude"}))
	undo()
	undo = failOn(t, s, "INSERT", "bot_threads")
	injected("create bot's main thread", s.CreateBot(ctx, &BotRow{Name: "x", Profile: "claude"}))
	undo()
	if _, err := s.GetBot(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a bot without its main thread was kept: %v", err)
	}

	b := &BotRow{Name: "billing", Profile: "claude"}
	if err := s.CreateBot(ctx, b); err != nil {
		t.Fatal(err)
	}
	main, err := s.MainBotThread(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	postTo := func(th *BotThread) error {
		return s.PostBotMessage(ctx, BotPost{Thread: th, Message: &BotMessage{BotID: b.ID, Role: BotMessageIn, Body: "x", OriginKind: "person"}, Delivery: &BotDelivery{}})
	}
	for _, c := range []struct{ op, table string }{{"UPDATE", "bot_threads"}, {"INSERT", "bot_messages"}, {"INSERT", "bot_deliveries"}} {
		undo := failOn(t, s, c.op, c.table)
		injected("post: "+c.op+" "+c.table, postTo(main))
		undo()
	}
	if n := count(t, s, `SELECT COUNT(*) FROM bot_messages`); n != 0 {
		t.Fatalf("failed posts left %d messages", n)
	}
	d := post(t, s, main, "x", "person", "")

	// Claiming: a failed write, a delivery that changed under the claim,
	// and a delivery that does not scan.
	lim := BotClaimLimits{MaxThreads: 1}
	undo = failOn(t, s, "UPDATE", "bot_deliveries")
	_, err = s.ClaimBotTurn(ctx, b.ID, lim)
	injected("claim", err)
	undo()
	if _, err := s.db.Exec(`CREATE TRIGGER skip_claim BEFORE UPDATE ON bot_deliveries BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimBotTurn(ctx, b.ID, lim); !errors.Is(err, ErrConflict) {
		t.Fatalf("an overtaken claim: %v", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER skip_claim`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE bot_deliveries SET depth = 'x' WHERE id = ?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimBotTurn(ctx, b.ID, lim); err == nil {
		t.Fatal("a delivery that does not scan was claimed")
	}
	if _, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{BotID: b.ID}); err == nil {
		t.Fatal("a delivery that does not scan was listed")
	}
	if _, err := s.db.Exec(`UPDATE bot_deliveries SET depth = 0 WHERE id = ?`, d.ID); err != nil {
		t.Fatal(err)
	}
	c, err := s.ClaimBotTurn(ctx, b.ID, lim)
	if err != nil || c == nil {
		t.Fatalf("claim: %+v %v", c, err)
	}
	if !DeliveryActive(c.Deliveries[0].Status) || DeliveryActive(DeliveryQueued) {
		t.Fatal("DeliveryActive")
	}

	// Finishing: a reply that cannot be stored, and deliveries that cannot.
	end := BotTurnEnd{TurnID: c.TurnID, ThreadID: main.ID, Status: DeliveryCompleted}
	undo = failOn(t, s, "INSERT", "bot_messages")
	end.Reply = &BotMessage{BotID: b.ID, Body: "r"}
	injected("finish: reply", s.FinishBotTurn(ctx, end))
	undo()
	undo = failOn(t, s, "UPDATE", "bot_deliveries")
	end.Reply = &BotMessage{BotID: b.ID, Body: "r"}
	injected("finish: deliveries", s.FinishBotTurn(ctx, end))
	undo()
	if n := count(t, s, `SELECT COUNT(*) FROM bot_messages WHERE role = ?`, BotMessageReply); n != 0 {
		t.Fatalf("failed finishes left %d replies", n)
	}
	if err := s.FinishBotTurn(ctx, end); err != nil {
		t.Fatal(err)
	}

	// Closing and deleting.
	task := &BotThread{BotID: b.ID, Kind: BotThreadTask}
	post(t, s, task, "x", "person", "")
	undo = failOn(t, s, "UPDATE", "bot_threads")
	injected("close", s.CloseBotThread(ctx, task.ID, "x"))
	undo()
	undo = failOn(t, s, "UPDATE", "bot_deliveries")
	injected("close: queued work", s.CloseBotThread(ctx, task.ID, "x"))
	undo()
	undo = failOn(t, s, "DELETE", "bot_deliveries")
	injected("delete", s.DeleteBot(ctx, b.ID))
	undo()
	if _, err := s.GetBot(ctx, b.ID); err != nil {
		t.Fatalf("a failed delete removed the bot: %v", err)
	}
}
