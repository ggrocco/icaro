package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// delegate posts a send_message from caller's delivery parent to callee,
// continuing the chain's thread there.
func delegate(t *testing.T, s *Store, callee, caller *BotRow, parent *BotDelivery, body string, budget int) (*BotDelivery, error) {
	t.Helper()
	th := &BotThread{BotID: callee.ID, Kind: BotThreadTask, Title: "From " + caller.Name, Key: "bot:" + caller.ID + "/" + parent.RootDeliveryID,
		OpenedByKind: "bot", OpenedByRef: caller.ID}
	m := &BotMessage{BotID: callee.ID, Role: BotMessageIn, Body: body, OriginKind: "bot", OriginRef: caller.ID, Actor: caller.Name}
	d := &BotDelivery{ParentDeliveryID: parent.ID, RootDeliveryID: parent.RootDeliveryID, Depth: parent.Depth + 1}
	err := s.PostBotMessage(context.Background(), BotPost{Thread: th, Message: m, Delivery: d, MaxPerRoot: budget})
	return d, err
}

// answers returns the answers posted to a caller's thread, oldest first.
func answers(t *testing.T, s *Store, threadID string) []*BotMessage {
	t.Helper()
	msgs, err := s.ListBotMessages(context.Background(), threadID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []*BotMessage
	for _, m := range msgs {
		if m.Role == BotMessageIn && m.ReplyTo != "" {
			out = append(out, m)
		}
	}
	return out
}

func TestBotDelegation(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		inboxClock(t)
		mk := func(name string) (*BotRow, *BotThread) {
			b := &BotRow{Name: name, Profile: "claude"}
			if err := s.CreateBot(ctx, b); err != nil {
				t.Fatal(err)
			}
			main, err := s.MainBotThread(ctx, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			return b, main
		}
		ana, anaMain := mk("ana")
		bea, _ := mk("bea")
		cid, _ := mk("cid")
		lim := BotClaimLimits{MaxThreads: 2, MaxMerge: 10, MaxBytes: 1 << 20}

		// A person asks ana; ana delegates twice to bea in one chain, and
		// both messages land in one task thread there.
		root := post(t, s, anaMain, "reconcile the invoices", "person", "")
		b1, err := delegate(t, s, bea, ana, root, "fetch them", 8)
		if err != nil {
			t.Fatal(err)
		}
		b2, err := delegate(t, s, bea, ana, root, "and the credit notes", 8)
		if err != nil {
			t.Fatal(err)
		}
		if b1.ThreadID != b2.ThreadID || b1.RootDeliveryID != root.ID || b1.ParentDeliveryID != root.ID || b1.Depth != 1 {
			t.Fatalf("one thread per chain and caller: %+v %+v", b1, b2)
		}
		th, err := s.GetBotThread(ctx, b1.ThreadID)
		if err != nil || th.Key != "bot:"+ana.ID+"/"+root.ID || th.OpenedByKind != "bot" || th.OpenedByRef != ana.ID {
			t.Fatalf("chain thread: %+v %v", th, err)
		}

		// bea's turn takes both and completes: ana gets one answer, the
		// reply, linked to the newest message and in the same chain.
		c, err := s.ClaimBotTurn(ctx, bea.ID, lim)
		if err != nil || c == nil || len(c.Deliveries) != 2 {
			t.Fatalf("claim: %+v %v", c, err)
		}
		reply := &BotMessage{BotID: bea.ID, Body: "Here they are.", ReplyTo: c.Messages[0].ID, OriginKind: "bot", OriginRef: bea.ID}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c.TurnID, ThreadID: th.ID, Status: DeliveryCompleted, Reply: reply}); err != nil {
			t.Fatal(err)
		}
		got := answers(t, s, anaMain.ID)
		if len(got) != 1 || got[0].Body != "Here they are." || got[0].ReplyTo != b2.MessageID || got[0].OriginKind != "bot" ||
			got[0].OriginRef != bea.ID || got[0].Actor != "bea" || got[0].BotID != ana.ID {
			t.Fatalf("answer: %+v", got)
		}
		ad, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{ThreadID: anaMain.ID, Statuses: []string{DeliveryQueued}})
		if err != nil || len(ad) != 2 || ad[0].MessageID != got[0].ID || ad[0].ParentDeliveryID != b2.ID || ad[0].RootDeliveryID != root.ID || ad[0].Depth != 1 {
			t.Fatalf("the answer's delivery does not deepen the chain: %+v %v", ad, err)
		}
		// Across bots, the origin filter tells a person's message from
		// the bots' ones.
		mine, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{OriginKinds: []string{"person"}})
		if err != nil || len(mine) != 1 || mine[0].ID != root.ID {
			t.Fatalf("a person's deliveries: %+v %v", mine, err)
		}
		if theirs, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{OriginKinds: []string{"bot", "workflow"}, Statuses: []string{DeliveryCompleted}}); err != nil ||
			len(theirs) != 2 || theirs[0].BotID != bea.ID {
			t.Fatalf("bots' deliveries: %+v %v", theirs, err)
		}

		// The chain's budget counts every delivery of the root, the answer
		// included: four of them, so a budget of four posts nothing more.
		if _, err := delegate(t, s, cid, ana, root, "one more", 4); !errors.Is(err, ErrBotRootBudget) {
			t.Fatalf("over the budget: %v", err)
		}
		if n := count(t, s, s.rebind(`SELECT COUNT(*) FROM bot_messages WHERE body = ?`), "one more"); n != 0 {
			t.Fatalf("a refused post stored %d messages", n)
		}
		if ts, _ := s.ListBotThreads(ctx, cid.ID, true); len(ts) != 1 {
			t.Fatalf("a refused post opened a thread: %+v", ts)
		}
		if _, err := delegate(t, s, cid, ana, &BotDelivery{ID: "d_gone", RootDeliveryID: "d_gone"}, "x", 4); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a chain whose root is gone: %v", err)
		}

		// ana's turn for the answer ends: an answer is never answered.
		c, err = s.ClaimBotTurn(ctx, ana.ID, lim)
		if err != nil || c == nil || c.TurnID != root.ID {
			t.Fatalf("ana's root turn: %+v %v", c, err)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c.TurnID, ThreadID: anaMain.ID, Status: DeliveryCompleted}); err != nil {
			t.Fatal(err)
		}
		c, err = s.ClaimBotTurn(ctx, ana.ID, lim)
		if err != nil || c == nil || c.Messages[0].ReplyTo == "" {
			t.Fatalf("ana's turn for the answer: %+v %v", c, err)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c.TurnID, ThreadID: anaMain.ID, Status: DeliveryFailed, Error: "x"}); err != nil {
			t.Fatal(err)
		}
		if n := len(answers(t, s, th.ID)); n != 0 {
			t.Fatalf("an answer was answered: %d", n)
		}

		// A delivery that ends without a reply says how it ended.
		root2 := post(t, s, anaMain, "second job", "person", "")
		f, err := delegate(t, s, cid, ana, root2, "try this", 32)
		if err != nil {
			t.Fatal(err)
		}
		c, err = s.ClaimBotTurn(ctx, cid.ID, lim)
		if err != nil || c == nil || c.TurnID != f.ID {
			t.Fatalf("cid's claim: %+v %v", c, err)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c.TurnID, ThreadID: f.ThreadID, Status: DeliveryFailed, Error: "the CLI exited 1"}); err != nil {
			t.Fatal(err)
		}
		last := func() *BotMessage {
			t.Helper()
			a := answers(t, s, anaMain.ID)
			return a[len(a)-1]
		}
		if m := last(); m.Body != "Bot cid did not answer: its delivery "+f.ID+" ended failed: the CLI exited 1" || m.ReplyTo != f.MessageID {
			t.Fatalf("failed: %+v", m)
		}
		// Completed without a reply, and without a reason.
		e, _ := delegate(t, s, cid, ana, root2, "again", 32)
		if c, err = s.ClaimBotTurn(ctx, cid.ID, lim); err != nil || c == nil {
			t.Fatalf("claim: %v", err)
		}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c.TurnID, ThreadID: e.ThreadID, Status: DeliveryCompleted, Reply: &BotMessage{BotID: cid.ID, Body: " \n"}}); err != nil {
			t.Fatal(err)
		}
		if m := last(); m.Body != "Bot cid did not answer: its delivery "+e.ID+" ended completed." {
			t.Fatalf("completed without a reply: %+v", m)
		}

		// Cancelling a queued delegation answers; so does closing its thread.
		q, _ := delegate(t, s, cid, ana, root2, "queued", 32)
		if err := s.CancelQueuedBotDelivery(ctx, q.ID, "cancelled by ana"); err != nil {
			t.Fatal(err)
		}
		if m := last(); !strings.HasSuffix(m.Body, "ended cancelled: cancelled by ana") || m.ReplyTo != q.MessageID {
			t.Fatalf("cancelled: %+v", m)
		}
		q, _ = delegate(t, s, cid, ana, root2, "queued too", 32)
		if err := s.CloseBotThread(ctx, q.ThreadID, "the thread was closed by ana"); err != nil {
			t.Fatal(err)
		}
		if m := last(); !strings.HasSuffix(m.Body, "ended cancelled: the thread was closed by ana") {
			t.Fatalf("closed: %+v", m)
		}

		// A restart interrupts a running delegation and answers it.
		r, _ := delegate(t, s, bea, ana, root2, "long job", 32)
		if c, err = s.ClaimBotTurn(ctx, bea.ID, lim); err != nil || c == nil || c.TurnID != r.ID {
			t.Fatalf("claim: %+v %v", c, err)
		}
		if n, err := s.InterruptBotDeliveries(ctx, "restarted"); err != nil || n != 1 {
			t.Fatalf("interrupt: %d %v", n, err)
		}
		if m := last(); !strings.HasSuffix(m.Body, "ended interrupted: restarted") || m.OriginRef != bea.ID {
			t.Fatalf("interrupted: %+v", m)
		}

		// A caller's closed thread takes no answer.
		task := &BotThread{BotID: ana.ID, Kind: BotThreadTask, Title: "side job"}
		side := post(t, s, task, "side job", "person", "")
		sq, _ := delegate(t, s, bea, ana, side, "for the side job", 32)
		if err := s.CloseBotThread(ctx, task.ID, "done"); err != nil {
			t.Fatal(err)
		}
		if err := s.CancelQueuedBotDelivery(ctx, sq.ID, "x"); err != nil {
			t.Fatal(err)
		}
		if n := len(answers(t, s, task.ID)); n != 0 {
			t.Fatalf("a closed thread took %d answers", n)
		}

		// Archiving a bot cancels its queue and answers the callers.
		aq, _ := delegate(t, s, cid, ana, root2, "before the archive", 32)
		if err := s.SetBotStatus(ctx, cid.ID, BotArchived, BotActive, BotPaused); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetBotDelivery(ctx, aq.ID); got.Status != DeliveryCancelled || got.Error != archiveReason {
			t.Fatalf("archived queue: %+v", got)
		}
		if m := last(); !strings.HasSuffix(m.Body, "ended cancelled: "+archiveReason) {
			t.Fatalf("archived: %+v", m)
		}
		if err := s.SetBotStatus(ctx, cid.ID, BotArchived, BotActive); !errors.Is(err, ErrConflict) {
			t.Fatalf("archived twice: %v", err)
		}

		// Deleting a bot answers the callers of what it had not finished.
		dq, _ := delegate(t, s, bea, ana, root2, "before the delete", 32)
		if err := s.DeleteBot(ctx, bea.ID); err != nil {
			t.Fatal(err)
		}
		if m := last(); !strings.HasSuffix(m.Body, "ended cancelled: "+deleteReason) || m.ReplyTo != dq.MessageID {
			t.Fatalf("deleted: %+v", m)
		}

		// An archived caller gets no answer.
		dan, _ := mk("dan")
		eve, eveMain := mk("eve")
		er := post(t, s, eveMain, "job", "person", "")
		dd, _ := delegate(t, s, dan, eve, er, "for eve", 32)
		if err := s.SetBotStatus(ctx, eve.ID, BotArchived, BotActive); err != nil {
			t.Fatal(err)
		}
		if err := s.CancelQueuedBotDelivery(ctx, dd.ID, "x"); err != nil {
			t.Fatal(err)
		}
		if n := len(answers(t, s, eveMain.ID)); n != 0 {
			t.Fatalf("an archived caller took %d answers", n)
		}
	})
}

func TestBotDelegationFailures(t *testing.T) {
	ctx := context.Background()
	s := sqliteStore(t)
	inboxClock(t)
	injected := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "injected failure") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	ana := &BotRow{Name: "ana", Profile: "claude"}
	bea := &BotRow{Name: "bea", Profile: "claude"}
	for _, b := range []*BotRow{ana, bea} {
		if err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	anaMain, _ := s.MainBotThread(ctx, ana.ID)
	root := post(t, s, anaMain, "job", "person", "")
	d, err := delegate(t, s, bea, ana, root, "work", 32)
	if err != nil {
		t.Fatal(err)
	}

	// The budget's lock and count, and the lookup of a keyed thread.
	undo := failOn(t, s, "UPDATE", "bot_deliveries")
	_, err = delegate(t, s, bea, ana, root, "x", 32)
	injected("budget lock", err)
	undo()
	undo = failOn(t, s, "INSERT", "bot_threads")
	if _, err := delegate(t, s, bea, ana, root, "x", 32); err != nil {
		t.Fatalf("an open keyed thread is continued, not inserted: %v", err)
	}
	undo()

	// Answers: each write of an answer fails the transition with it.
	for _, c := range []struct{ op, table string }{{"UPDATE", "bot_threads"}, {"INSERT", "bot_messages"}, {"INSERT", "bot_deliveries"}} {
		undo := failOn(t, s, c.op, c.table)
		injected("cancel: "+c.op+" "+c.table, s.CancelQueuedBotDelivery(ctx, d.ID, "x"))
		undo()
	}
	if got, _ := s.GetBotDelivery(ctx, d.ID); got.Status != DeliveryQueued {
		t.Fatalf("a failed answer kept the cancel: %+v", got)
	}

	// Each transition fails when its delegated deliveries cannot be read.
	if _, err := s.db.Exec(`UPDATE bot_deliveries SET depth = 'x' WHERE id = ?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelQueuedBotDelivery(ctx, d.ID, "x"); err == nil {
		t.Fatal("cancel read a delivery that does not scan")
	}
	if err := s.CloseBotThread(ctx, d.ThreadID, "x"); err == nil {
		t.Fatal("close read a delivery that does not scan")
	}
	if err := s.SetBotStatus(ctx, bea.ID, BotArchived, BotActive); err == nil {
		t.Fatal("archive read a delivery that does not scan")
	}
	if err := s.DeleteBot(ctx, bea.ID); err == nil {
		t.Fatal("delete read a delivery that does not scan")
	}
	if _, err := s.db.Exec(`UPDATE bot_deliveries SET status = ? WHERE id = ?`, DeliveryRunning, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InterruptBotDeliveries(ctx, "x"); err == nil {
		t.Fatal("interrupt read a delivery that does not scan")
	}
	if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: d.ID, ThreadID: d.ThreadID, Status: DeliveryCompleted}); err == nil {
		t.Fatal("finish read a delivery that does not scan")
	}
	if _, err := s.db.Exec(`UPDATE bot_deliveries SET depth = 1, turn_id = id WHERE id = ?`, d.ID); err != nil {
		t.Fatal(err)
	}

	// The writes after the answers were read.
	undo = failOn(t, s, "UPDATE", "bot_deliveries")
	_, err = s.InterruptBotDeliveries(ctx, "x")
	injected("interrupt", err)
	undo()
	undo = failOn(t, s, "INSERT", "bot_messages")
	injected("finish: answer", s.FinishBotTurn(ctx, BotTurnEnd{TurnID: d.ID, ThreadID: d.ThreadID, Status: DeliveryCompleted}))
	undo()
	undo = failOn(t, s, "UPDATE", "bot_threads")
	injected("finish: thread", s.FinishBotTurn(ctx, BotTurnEnd{TurnID: d.ID, ThreadID: d.ThreadID, Status: DeliveryCompleted}))
	undo()
	if _, err := s.db.Exec(`UPDATE bot_deliveries SET status = ? WHERE id = ?`, DeliveryQueued, d.ID); err != nil {
		t.Fatal(err)
	}
	q, err := delegate(t, s, bea, ana, root, "queued", 32)
	if err != nil {
		t.Fatal(err)
	}
	undo = failOn(t, s, "INSERT", "bot_messages")
	injected("close: answer", s.CloseBotThread(ctx, q.ThreadID, "x"))
	undo()
	undo = failOn(t, s, "UPDATE", "bot_deliveries")
	injected("archive: cancel", s.SetBotStatus(ctx, bea.ID, BotArchived, BotActive))
	undo()
	undo = failOn(t, s, "INSERT", "bot_messages")
	injected("archive: answer", s.SetBotStatus(ctx, bea.ID, BotArchived, BotActive))
	injected("delete: answer", s.DeleteBot(ctx, bea.ID))
	undo()
	if got, _ := s.GetBot(ctx, bea.ID); got.Status != BotActive {
		t.Fatalf("a failed archive kept the status: %+v", got)
	}
}
