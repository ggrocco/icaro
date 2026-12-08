package service

import (
	"context"
	"testing"

	"icaro/internal/store"
)

func TestBotStepNamesAKnownBot(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	y := `version: 1
name: nightly
triggers: [{type: manual}]
steps:
  - id: ask
    bot: {name: billing-bot, message: "Reconcile"}
`
	_, issues, err := svc.ValidateWorkflow(ctx, y)
	if err != nil || len(issues) != 1 || issues[0].Path != "/steps/0/bot/name" {
		t.Fatalf("an unknown bot: %v %v", issues, err)
	}
	if err := svc.store.CreateBot(ctx, &store.BotRow{ID: "b1", Name: "billing-bot", Profile: "claude", Status: store.BotPaused, CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, issues, _ := svc.ValidateWorkflow(ctx, y); len(issues) != 0 {
		t.Fatalf("a paused bot is known; it fails the step at run time: %v", issues)
	}
	if _, err := svc.ApplyWorkflow(ctx, y, "t"); err != nil {
		t.Fatal(err)
	}

	// The run view shows the step's bot, then its delivery once posted.
	run, err := svc.StartRun(ctx, "nightly", nil, "ana")
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetRun(ctx, run.ID)
	if err != nil || got.Steps[0].Bot == nil || *got.Steps[0].Bot != (BotStepInfo{Bot: "billing-bot"}) {
		t.Fatalf("%+v %v", got.Steps[0].Bot, err)
	}
	th := &store.BotThread{BotID: "b1", Kind: store.BotThreadTask, Title: "nightly / ask"}
	m := &store.BotMessage{BotID: "b1", Role: store.BotMessageIn, Body: "Reconcile", OriginKind: "workflow", OriginRef: run.ID + "/ask"}
	d := &store.BotDelivery{}
	if err := svc.store.PostBotMessage(ctx, store.BotPost{Thread: th, Message: m, Delivery: d, Step: &store.BotStepBooking{RunID: run.ID, StepID: "ask"}}); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.GetRun(ctx, run.ID)
	if b := got.Steps[0].Bot; *b != (BotStepInfo{Bot: "billing-bot", DeliveryID: d.ID, Status: store.DeliveryQueued, ThreadID: th.ID}) {
		t.Fatalf("%+v", b)
	}

	// Without the bot list, the check is skipped.
	hide(t, svc, "bots")
	if opts := svc.validateOptions(ctx); opts.Bots != nil {
		t.Fatal(opts.Bots)
	}
	if _, issues, _ := svc.ValidateWorkflow(ctx, y); len(issues) != 0 {
		t.Fatal(issues)
	}
}
