package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestBotHandoffs(t *testing.T) {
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
		bea, beaMain := mk("bea")
		comp, err := s.EnsureComputer(ctx, ComputerOwnerBot, bea.ID, "web")
		if err != nil {
			t.Fatal(err)
		}
		lim := BotClaimLimits{MaxThreads: 1, MaxMerge: 10, MaxBytes: 1 << 20}
		root := post(t, s, anaMain, "pay the invoice", "person", "")
		ask := func(body string) *BotDelivery {
			t.Helper()
			d, err := delegate(t, s, bea, ana, root, body, 64)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		claim := func() *BotTurnClaim {
			t.Helper()
			c, err := s.ClaimBotTurn(ctx, bea.ID, lim)
			if err != nil || c == nil {
				t.Fatalf("claim: %+v %v", c, err)
			}
			if err := s.StartBotTurn(ctx, c.TurnID); err != nil {
				t.Fatal(err)
			}
			return c
		}
		handoff := func(c *BotTurnClaim) *TakeoverRow {
			t.Helper()
			r := &TakeoverRow{ComputerID: comp.ID, RequestedBy: bea.ID, DeliveryID: c.TurnID, Tab: "tab1", Message: "Solve the captcha"}
			if err := s.RequestTakeover(ctx, r); err != nil {
				t.Fatal(err)
			}
			return r
		}
		finish := func(c *BotTurnClaim, status, reply string) {
			t.Helper()
			e := BotTurnEnd{TurnID: c.TurnID, ThreadID: c.Thread.ID, Status: status}
			if reply != "" {
				e.Reply = &BotMessage{BotID: bea.ID, Body: reply, OriginKind: "bot", OriginRef: bea.ID}
			}
			if err := s.FinishBotTurn(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
		status := func(d *BotDelivery) *BotDelivery {
			t.Helper()
			got, err := s.GetBotDelivery(ctx, d.ID)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		lastAnswer := func() string {
			t.Helper()
			got := answers(t, s, anaMain.ID)
			if len(got) == 0 {
				return ""
			}
			return got[len(got)-1].Body
		}

		// A turn that hands off parks its delivery: nobody is answered.
		b1 := ask("log in to the portal")
		c := claim()
		handoff(c)
		finish(c, DeliveryCompleted, "I asked a person to solve the captcha.")
		if d := status(b1); d.Status != DeliveryWaiting || d.Error != "handoff" || d.ReplyMessageID == "" || d.FinishedAt != nil {
			t.Fatalf("parked: %+v", d)
		}
		if got := answers(t, s, anaMain.ID); len(got) != 0 {
			t.Fatalf("a parked delivery answers nobody: %+v", got)
		}
		if c, err := s.ClaimBotTurn(ctx, bea.ID, lim); err != nil || c != nil {
			t.Fatalf("a parked delivery is not claimed: %+v %v", c, err)
		}

		// A person takes control and hands it back: the delivery is queued
		// again with the resume message, which keeps the request's origin.
		if _, err := s.TakeControl(ctx, comp.ID, "carla", Now()); err != nil {
			t.Fatal(err)
		}
		tk, resumed, err := s.ReturnTakeover(ctx, comp.ID, "dan", Now())
		if err != nil || !resumed || tk.Outcome != TakeoverReturned || tk.Actor != "carla" || tk.EndedAt == nil {
			t.Fatalf("return: %+v %v %v", tk, resumed, err)
		}
		d := status(b1)
		if d.Status != DeliveryQueued || d.Error != "" || d.ResumeMessageID == "" {
			t.Fatalf("resumed: %+v", d)
		}
		m, err := s.GetBotMessage(ctx, d.ResumeMessageID)
		if err != nil || m.Body != ResumeText || m.OriginKind != "bot" || m.OriginRef != ana.ID || m.Actor != "dan" || m.ThreadID != b1.ThreadID || m.Role != BotMessageIn {
			t.Fatalf("resume message: %+v %v", m, err)
		}
		c = claim()
		if len(c.Messages) != 1 || c.Messages[0].ID != m.ID || c.Deliveries[0].ID != b1.ID {
			t.Fatalf("the resumed turn reads the resume message: %+v", c.Messages)
		}
		// The earlier request is no handoff of this turn.
		finish(c, DeliveryCompleted, "Paid.")
		if d := status(b1); d.Status != DeliveryCompleted || lastAnswer() != "Paid." {
			t.Fatalf("the resumed turn answers the caller: %+v %q", d, lastAnswer())
		}
		if _, _, err := s.ReturnTakeover(ctx, comp.ID, "dan", Now()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("nothing to return: %v", err)
		}

		// Cancelling a request cancels the parked delivery, failed turns
		// included, and answers its caller.
		b2 := ask("renew the domain")
		c = claim()
		handoff(c)
		finish(c, DeliveryFailed, "")
		if d := status(b2); d.Status != DeliveryWaiting {
			t.Fatalf("a failed turn that handed off parks too: %+v", d)
		}
		tk, err = s.CancelTakeover(ctx, comp.ID, "carla", TakeoverCancelled, "cancelled by carla", Now())
		if err != nil || tk.Outcome != TakeoverCancelled || tk.Actor != "carla" {
			t.Fatalf("cancel: %+v %v", tk, err)
		}
		if d := status(b2); d.Status != DeliveryCancelled || d.Error != "cancelled by carla" || d.FinishedAt == nil ||
			!strings.Contains(lastAnswer(), "ended cancelled: cancelled by carla") {
			t.Fatalf("cancelled: %+v %q", d, lastAnswer())
		}
		if _, err := s.CancelTakeover(ctx, comp.ID, "carla", TakeoverCancelled, "x", Now()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("nothing to cancel: %v", err)
		}

		// Handed back before the turn ended: the end resumes it at once.
		b3 := ask("download the receipt")
		c = claim()
		handoff(c)
		if _, err := s.TakeControl(ctx, comp.ID, "carla", Now()); err != nil {
			t.Fatal(err)
		}
		if _, resumed, err := s.ReturnTakeover(ctx, comp.ID, "carla", Now()); err != nil || resumed {
			t.Fatalf("a running turn resumes when it ends: %v %v", resumed, err)
		}
		finish(c, DeliveryCompleted, "Waiting for a person.")
		if d := status(b3); d.Status != DeliveryQueued || d.ResumeMessageID == "" {
			t.Fatalf("resumed at its end: %+v", d)
		}
		c = claim()
		finish(c, DeliveryCompleted, "Downloaded.")

		// Cancelled before the turn ended: the turn's end cancels it.
		b4 := ask("close the account")
		c = claim()
		handoff(c)
		if _, err := s.CancelTakeover(ctx, comp.ID, "carla", TakeoverCancelled, "unused", Now()); err != nil {
			t.Fatal(err)
		}
		finish(c, DeliveryCompleted, "Waiting for a person.")
		if d := status(b4); d.Status != DeliveryCancelled || d.Error != "a person cancelled the handoff" {
			t.Fatalf("cancelled at its end: %+v", d)
		}

		// A lease lost without a decision files the bot's request again.
		b5 := ask("check the statement")
		c = claim()
		first := handoff(c)
		finish(c, DeliveryCompleted, "")
		lease, err := s.TakeControl(ctx, comp.ID, "carla", Now())
		if err != nil {
			t.Fatal(err)
		}
		ended, refiled, err := s.ReleaseTakeover(ctx, lease.ID, TakeoverCancelled, Now())
		if err != nil || ended.ID != first.ID || ended.Outcome != TakeoverCancelled || refiled == nil || refiled.ID == first.ID ||
			refiled.Status != TakeoverRequested || refiled.DeliveryID != c.TurnID || refiled.Tab != "tab1" || refiled.Message != "Solve the captcha" || refiled.Actor != "" {
			t.Fatalf("release: %+v %+v %v", ended, refiled, err)
		}
		if _, _, err := s.ReleaseTakeover(ctx, lease.ID, TakeoverCancelled, Now()); !errors.Is(err, ErrConflict) {
			t.Fatalf("an ended lease: %v", err)
		}
		if _, _, err := s.ReleaseTakeover(ctx, refiled.ID, TakeoverCancelled, Now()); !errors.Is(err, ErrConflict) {
			t.Fatalf("a request is no lease: %v", err)
		}
		if _, _, err := s.ReleaseTakeover(ctx, "tk_none", TakeoverCancelled, Now()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
		lease, err = s.TakeControl(ctx, comp.ID, "carla", Now())
		if err != nil || lease.ID != refiled.ID {
			t.Fatalf("take the request again: %+v %v", lease, err)
		}
		if _, refiled, err = s.ReleaseTakeover(ctx, lease.ID, TakeoverExpired, Now()); err != nil || refiled == nil {
			t.Fatalf("expired: %+v %v", refiled, err)
		}
		// Its step's deadline cancels the parked delivery and expires the
		// request.
		if err := s.CancelWaitingBotDelivery(ctx, b5.ID, "the workflow step timed out after 1h", TakeoverExpired); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetTakeover(ctx, refiled.ID); err != nil || got.Status != TakeoverEnded || got.Outcome != TakeoverExpired {
			t.Fatalf("expired with its delivery: %+v %v", got, err)
		}
		if d := status(b5); d.Status != DeliveryCancelled || !strings.Contains(lastAnswer(), "timed out") {
			t.Fatalf("deadline: %+v %q", d, lastAnswer())
		}
		if err := s.CancelWaitingBotDelivery(ctx, b5.ID, "x", TakeoverExpired); !errors.Is(err, ErrConflict) {
			t.Fatalf("not waiting: %v", err)
		}
		if err := s.CancelWaitingBotDelivery(ctx, "d_none", "x", TakeoverExpired); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}

		// A person's own lease has no request to file again.
		lease, err = s.TakeControl(ctx, comp.ID, "carla", Now())
		if err != nil {
			t.Fatal(err)
		}
		if ended, refiled, err := s.ReleaseTakeover(ctx, lease.ID, TakeoverCancelled, Now()); err != nil || refiled != nil || ended.Actor != "carla" {
			t.Fatalf("a person's lease: %+v %+v %v", ended, refiled, err)
		}

		// A turn interrupted after handing off ends its request.
		b6 := ask("print it")
		c = claim()
		r := handoff(c)
		finish(c, DeliveryInterrupted, "")
		if got, _ := s.GetTakeover(ctx, r.ID); got.Status != TakeoverEnded || got.Outcome != TakeoverCancelled || status(b6).Status != DeliveryInterrupted {
			t.Fatalf("interrupted: %+v", got)
		}
		// So does the daemon interrupting it at startup.
		ask("print it again")
		c = claim()
		r = handoff(c)
		if _, err := s.InterruptBotDeliveries(ctx, "the daemon stopped"); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetTakeover(ctx, r.ID); got.Status != TakeoverEnded {
			t.Fatalf("interrupted at startup: %+v", got)
		}

		// Closing the thread cancels what waits in it.
		b8 := ask("one more")
		c = claim()
		r = handoff(c)
		finish(c, DeliveryCompleted, "")
		if err := s.CloseBotThread(ctx, b8.ThreadID, "closed by ana"); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetTakeover(ctx, r.ID); got.Status != TakeoverEnded || status(b8).Status != DeliveryCancelled {
			t.Fatalf("closed: %+v %+v", got, status(b8))
		}

		// Deliveries merged into one turn are resumed together, with one
		// resume message.
		m1 := post(t, s, beaMain, "first", "person", "")
		m2 := post(t, s, beaMain, "second", "person", "")
		c = claim()
		if len(c.Deliveries) != 2 {
			t.Fatalf("merged: %+v", c.Deliveries)
		}
		handoff(c)
		finish(c, DeliveryCompleted, "")
		if _, resumed, err := s.ReturnTakeover(ctx, comp.ID, "carla", Now()); err != nil || !resumed {
			t.Fatalf("return a merged turn: %v %v", resumed, err)
		}
		c = claim()
		if len(c.Deliveries) != 2 || len(c.Messages) != 1 || c.Messages[0].Body != ResumeText || c.Messages[0].OriginKind != "person" {
			t.Fatalf("one resume message for the merged turn: %+v %+v", c.Deliveries, c.Messages)
		}
		finish(c, DeliveryCompleted, "Both done.")
		if status(m1).Status != DeliveryCompleted || status(m2).Status != DeliveryCompleted {
			t.Fatal("merged deliveries complete together")
		}

		// Archiving the bot cancels a parked delivery and its request.
		b9 := post(t, s, beaMain, "last", "person", "")
		c = claim()
		r = handoff(c)
		finish(c, DeliveryCompleted, "")
		if err := s.SetBotStatus(ctx, bea.ID, BotArchived, BotActive); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetTakeover(ctx, r.ID); got.Status != TakeoverEnded || status(b9).Status != DeliveryCancelled {
			t.Fatalf("archived: %+v %+v", got, status(b9))
		}
	})
}

// TestBotHandoffFailures injects a failure at each write a handoff makes:
// every one surfaces, and a failed transaction leaves the delivery and the
// takeover as they were.
func TestBotHandoffFailures(t *testing.T) {
	ctx := context.Background()
	s := sqliteStore(t)
	inboxClock(t)
	injected := func(name string, err error) {
		t.Helper()
		if !isInjected(err) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// skipped makes every op on table change nothing, as when another
	// writer moved the row first.
	skipped := func(op, table string) func() {
		t.Helper()
		name := "skip_" + strings.ToLower(op) + "_" + table
		if _, err := s.db.Exec(`CREATE TRIGGER ` + name + ` BEFORE ` + op + ` ON ` + table + ` BEGIN SELECT RAISE(IGNORE); END`); err != nil {
			t.Fatal(err)
		}
		return func() {
			if _, err := s.db.Exec(`DROP TRIGGER ` + name); err != nil {
				t.Fatal(err)
			}
		}
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := s.db.Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
			t.Fatal(err)
		}
	}
	b := &BotRow{Name: "bea", Profile: "claude"}
	if err := s.CreateBot(ctx, b); err != nil {
		t.Fatal(err)
	}
	main, err := s.MainBotThread(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	comp, err := s.EnsureComputer(ctx, ComputerOwnerBot, b.ID, "web")
	if err != nil {
		t.Fatal(err)
	}
	lim := BotClaimLimits{MaxThreads: 1, MaxMerge: 10, MaxBytes: 1 << 20}
	claim := func() *BotTurnClaim {
		t.Helper()
		c, err := s.ClaimBotTurn(ctx, b.ID, lim)
		if err != nil || c == nil {
			t.Fatalf("claim: %+v %v", c, err)
		}
		if err := s.StartBotTurn(ctx, c.TurnID); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// ask posts a request and starts the turn that hands it off.
	ask := func(body string) (*BotDelivery, *BotTurnClaim) {
		t.Helper()
		d := post(t, s, main, body, "person", "")
		c := claim()
		r := &TakeoverRow{ComputerID: comp.ID, RequestedBy: b.ID, DeliveryID: c.TurnID, Tab: "tab1", Message: "Solve the captcha"}
		if err := s.RequestTakeover(ctx, r); err != nil {
			t.Fatal(err)
		}
		return d, c
	}
	end := func(c *BotTurnClaim) BotTurnEnd {
		return BotTurnEnd{TurnID: c.TurnID, ThreadID: c.Thread.ID, Status: DeliveryCompleted}
	}
	status := func(d *BotDelivery) *BotDelivery {
		t.Helper()
		got, err := s.GetBotDelivery(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	open := func() *TakeoverRow {
		t.Helper()
		o, err := s.OpenTakeover(ctx, comp.ID)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}

	// Parking: a failed write, a delivery that moved under it, a failed
	// thread update, and a request that cannot be read.
	d1, c1 := ask("log in")
	undo := failOn(t, s, "UPDATE", "bot_deliveries")
	injected("park", s.FinishBotTurn(ctx, end(c1)))
	undo()
	undo = skipped("UPDATE", "bot_deliveries")
	if err := s.FinishBotTurn(ctx, end(c1)); !errors.Is(err, ErrConflict) {
		t.Fatalf("a delivery that moved under the park: %v", err)
	}
	undo()
	undo = failOn(t, s, "UPDATE", "bot_threads")
	injected("park's thread", s.FinishBotTurn(ctx, end(c1)))
	undo()
	rename("computer_takeovers", "takeovers_gone")
	if err := s.FinishBotTurn(ctx, end(c1)); err == nil {
		t.Fatal("a turn ended without reading its handoff")
	}
	if _, err := s.TakeControl(ctx, comp.ID, "carla", Now()); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("a take without reading the open takeover: %v", err)
	}
	rename("takeovers_gone", "computer_takeovers")
	if d := status(d1); d.Status != DeliveryRunning {
		t.Fatalf("a failed park was kept: %+v", d)
	}

	// Taking and returning: failed and overtaken writes.
	undo = failOn(t, s, "UPDATE", "computer_takeovers")
	_, err = s.TakeControl(ctx, comp.ID, "carla", Now())
	injected("take", err)
	_, _, err = s.ReturnTakeover(ctx, comp.ID, "carla", Now())
	injected("return", err)
	undo()
	undo = skipped("UPDATE", "computer_takeovers")
	if _, err := s.TakeControl(ctx, comp.ID, "carla", Now()); !errors.Is(err, ErrConflict) {
		t.Fatalf("a request taken by someone else in between: %v", err)
	}
	if _, _, err := s.ReturnTakeover(ctx, comp.ID, "carla", Now()); !errors.Is(err, ErrConflict) {
		t.Fatalf("a takeover that moved under the return: %v", err)
	}
	undo()
	if o := open(); o.Status != TakeoverRequested {
		t.Fatalf("failed takes left the request %+v", o)
	}
	if _, err := s.TakeControl(ctx, comp.ID, "carla", Now()); err != nil {
		t.Fatal(err)
	}
	// Handed back while the turn still runs: nothing waits yet, and the
	// turn's end resumes it, failing with the resume message's write.
	if _, resumed, err := s.ReturnTakeover(ctx, comp.ID, "carla", Now()); err != nil || resumed {
		t.Fatalf("return during the turn: %v %v", resumed, err)
	}
	undo = failOn(t, s, "INSERT", "bot_messages")
	injected("resume", s.FinishBotTurn(ctx, end(c1)))
	undo()
	if err := s.FinishBotTurn(ctx, end(c1)); err != nil {
		t.Fatal(err)
	}
	if d := status(d1); d.Status != DeliveryQueued || d.ResumeMessageID == "" {
		t.Fatalf("resumed at the turn's end: %+v", d)
	}
	if err := s.FinishBotTurn(ctx, end(claim())); err != nil {
		t.Fatal(err)
	}

	// Cancelling a parked request: failed writes keep it waiting.
	d2, c2 := ask("renew the domain")
	if err := s.FinishBotTurn(ctx, end(c2)); err != nil {
		t.Fatal(err)
	}
	undo = failOn(t, s, "UPDATE", "computer_takeovers")
	_, err = s.CancelTakeover(ctx, comp.ID, "carla", TakeoverCancelled, "no", Now())
	injected("cancel", err)
	undo()
	undo = failOn(t, s, "UPDATE", "bot_deliveries")
	_, err = s.CancelTakeover(ctx, comp.ID, "carla", TakeoverCancelled, "no", Now())
	injected("cancel the parked delivery", err)
	injected("cancel the waiting delivery", s.CancelWaitingBotDelivery(ctx, d2.ID, "no", TakeoverCancelled))
	undo()
	if d := status(d2); d.Status != DeliveryWaiting || open().Status != TakeoverRequested {
		t.Fatalf("failed cancels were kept: %+v", d)
	}
	if err := s.CancelWaitingBotDelivery(ctx, d2.ID, "no", TakeoverCancelled); err != nil {
		t.Fatal(err)
	}

	// A request that expires while its turn runs cancels the turn when
	// it ends.
	d3, c3 := ask("file the report")
	if _, err := s.CancelTakeover(ctx, comp.ID, "", TakeoverExpired, "the step's deadline passed", Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishBotTurn(ctx, end(c3)); err != nil {
		t.Fatal(err)
	}
	if d := status(d3); d.Status != DeliveryCancelled || d.Error != "the handoff expired" {
		t.Fatalf("expired during the turn: %+v", d)
	}

	// A person's own lease: a failed start, a cancel with no turn behind
	// it, and a failed release.
	undo = failOn(t, s, "INSERT", "computer_takeovers")
	_, err = s.TakeControl(ctx, comp.ID, "carla", Now())
	injected("start a lease", err)
	undo()
	if _, err := s.TakeControl(ctx, comp.ID, "carla", Now()); err != nil {
		t.Fatal(err)
	}
	if tk, err := s.CancelTakeover(ctx, comp.ID, "carla", TakeoverCancelled, "", Now()); err != nil || tk.DeliveryID != "" || tk.Outcome != TakeoverCancelled {
		t.Fatalf("cancel a person's own lease: %+v %v", tk, err)
	}
	own, err := s.TakeControl(ctx, comp.ID, "carla", Now())
	if err != nil {
		t.Fatal(err)
	}
	undo = failOn(t, s, "UPDATE", "computer_takeovers")
	_, _, err = s.ReleaseTakeover(ctx, own.ID, TakeoverCancelled, Now())
	injected("release", err)
	undo()
	if ended, refiled, err := s.ReleaseTakeover(ctx, own.ID, TakeoverCancelled, Now()); err != nil || ended.ID != own.ID || refiled != nil {
		t.Fatalf("release a person's own lease: %+v %+v %v", ended, refiled, err)
	}

	// A bot's lease released with nobody deciding files its request
	// again; a failed refile keeps the lease.
	d4, c4 := ask("pay the invoice")
	if err := s.FinishBotTurn(ctx, end(c4)); err != nil {
		t.Fatal(err)
	}
	lease, err := s.TakeControl(ctx, comp.ID, "carla", Now())
	if err != nil {
		t.Fatal(err)
	}
	undo = failOn(t, s, "INSERT", "computer_takeovers")
	_, _, err = s.ReleaseTakeover(ctx, lease.ID, TakeoverCancelled, Now())
	injected("refile", err)
	undo()
	if o := open(); o.ID != lease.ID || o.Status != TakeoverActive {
		t.Fatalf("a failed refile ended the lease: %+v", o)
	}
	if _, refiled, err := s.ReleaseTakeover(ctx, lease.ID, TakeoverCancelled, Now()); err != nil || refiled == nil || refiled.DeliveryID != c4.TurnID {
		t.Fatalf("refiled: %+v %v", refiled, err)
	}
	if d := status(d4); d.Status != DeliveryWaiting {
		t.Fatalf("the request still waits: %+v", d)
	}
}
