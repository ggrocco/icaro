package bots

import (
	"context"
	"strings"
	"testing"

	"icaro/internal/store"
	"icaro/internal/workflow"
)

// handoff asks a person to take bot's computer during turn ft, as
// browser_handoff does.
func handoff(t *testing.T, db *store.Store, bot *Bot, ft *fakeTurn) *store.TakeoverRow {
	t.Helper()
	c, err := db.EnsureComputer(context.Background(), store.ComputerOwnerBot, bot.ID, "web")
	if err != nil {
		t.Fatal(err)
	}
	r := &store.TakeoverRow{ComputerID: c.ID, RequestedBy: bot.ID, DeliveryID: ft.ID, Tab: "t_1", Message: "Solve the captcha"}
	if err := db.RequestTakeover(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return r
}

func takeover(t *testing.T, db *store.Store, id string) *store.TakeoverRow {
	t.Helper()
	r, err := db.GetTakeover(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestInboxHandoff: a turn that hands its browser to a person parks its
// delivery as waiting, answering nobody; handed back, it runs again with
// the resume message; cancelled, its caller is answered.
func TestInboxHandoff(t *testing.T) {
	ctx := context.Background()
	it := newInboxTest(t)
	b := it.bot(t, "billing")

	r := it.send(t, "billing", "Pay the invoice.")
	ft := it.turn(t)
	req := handoff(t, it.db, b, ft)
	ft.end <- Outcome{Status: TurnCompleted, Reply: "A person is solving the captcha."}
	d := it.wait(t, "billing", r.Delivery.ID, DeliveryWaiting)
	if d.Error != "handoff" || d.ReplyMessageID == "" {
		t.Fatalf("parked %+v", d) // what the bot said before it waits stays in the thread
	}
	parkedReply := d.ReplyMessageID
	it.noTurn(t)

	// Handed back, the delivery runs again, reading the resume message.
	if _, resumed, err := it.db.ReturnTakeover(ctx, req.ComputerID, "ana", store.Now()); err != nil || !resumed {
		t.Fatalf("return: %v %v", resumed, err)
	}
	it.in.Poke(b.ID)
	ft = it.turn(t)
	if ft.ID != r.Delivery.ID || ft.Text != store.ResumeText {
		t.Fatalf("resumed turn %s: %q", ft.ID, ft.Text)
	}
	ft.end <- Outcome{Status: TurnCompleted, Reply: "Paid."}
	if d := it.wait(t, "billing", r.Delivery.ID, DeliveryCompleted); d.ReplyMessageID == "" || d.ReplyMessageID == parkedReply {
		t.Fatalf("no reply %+v", d)
	}

	// A person cancels a waiting delivery: the handoff ends with it.
	r = it.send(t, "billing", "File the report.")
	ft = it.turn(t)
	req = handoff(t, it.db, b, ft)
	ft.end <- Outcome{Status: TurnCompleted}
	it.wait(t, "billing", r.Delivery.ID, DeliveryWaiting)
	got, err := it.in.Cancel(ctx, "billing", r.Delivery.ID, "ana")
	if err != nil || got.Status != DeliveryCancelled || got.Error != "cancelled by ana" {
		t.Fatalf("cancel %+v %v", got, err)
	}
	if tk := takeover(t, it.db, req.ID); tk.Status != store.TakeoverEnded || tk.Outcome != store.TakeoverCancelled {
		t.Fatalf("takeover %+v", tk)
	}

	// A step's deadline expires a handoff nobody answered.
	run := stepRun(t, it.db)
	id, err := it.in.PostStep(ctx, workflow.BotStepPost{Bot: "billing", Workflow: "nightly", RunID: run.ID, StepID: "ask",
		Message: "Reconcile the invoices", IdempotencyKey: "bot:" + run.ID + ":ask:1"})
	if err != nil {
		t.Fatal(err)
	}
	ft = it.turn(t)
	req = handoff(t, it.db, b, ft)
	ft.end <- Outcome{Status: TurnCompleted}
	it.wait(t, "billing", id, DeliveryWaiting)
	if err := it.in.CancelStep(ctx, id, "the step timed out after 1h"); err != nil {
		t.Fatal(err)
	}
	if d := it.wait(t, "billing", id, DeliveryCancelled); d.Error != "the step timed out after 1h" {
		t.Fatalf("%+v", d)
	}
	if tk := takeover(t, it.db, req.ID); tk.Outcome != store.TakeoverExpired {
		t.Fatalf("takeover %+v", tk)
	}
}

// TestBotToolsInterruptWaiting: a bot can interrupt a delivery it asked
// for that waits on a person.
func TestBotToolsInterruptWaiting(t *testing.T) {
	tt := newToolsTest(t, 2, 32)
	alpha, beta := tt.bot(t, "alpha"), tt.bot(t, "beta")
	tt.send(t, "alpha", "Find out about invoice 42.")
	ft1 := tt.turn(t)
	a := tt.client(t, alpha, ft1.ID)
	d1 := send(t, a, "beta", "Log in to the portal.")
	ft2 := tt.turn(t)
	req := handoff(t, tt.db, beta, ft2)
	ft2.end <- Outcome{Status: TurnCompleted}
	tt.wait(t, "beta", d1.Delivery, DeliveryWaiting)

	var stopped Delivery
	if msg := call(t, a, ToolInterrupt, map[string]any{"delivery": d1.Delivery}, &stopped); msg != "" ||
		stopped.Status != DeliveryCancelled || stopped.Error != "interrupted by bot alpha" {
		t.Fatalf("%q %+v", msg, stopped)
	}
	if tk := takeover(t, tt.db, req.ID); tk.Outcome != store.TakeoverCancelled {
		t.Fatalf("takeover %+v", tk)
	}
	refused(t, a, ToolInterrupt, map[string]any{"delivery": d1.Delivery}, "is cancelled and cannot be interrupted")
	ft1.end <- Outcome{Status: TurnCompleted, Reply: "beta could not log in"}
	// alpha hears how its request ended.
	ft := tt.turn(t)
	if ft.BotID != alpha.ID || !strings.Contains(ft.Text, "interrupted by bot alpha") {
		t.Fatalf("alpha's answer %q", ft.Text)
	}
	ft.end <- Outcome{Status: TurnCompleted}
}
