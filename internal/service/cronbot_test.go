package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"icaro/internal/bots"
	"icaro/internal/container/docker"
	"icaro/internal/scheduler"
	"icaro/internal/store"
	"icaro/internal/workflow/engine"
)

const nightlyYAML = `
version: 1
name: nightly
triggers: [{type: cron, cron: "0 3 * * *"}]
steps:
  - id: ask
    bot:
      name: billing
      message: "Reconcile the invoices due ${{ trigger.scheduled_at }}"
  - id: report
    needs: [ask]
    image: img
    command: "report ${{ steps.ask.outputs.reply }}"
`

const pingYAML = `
version: 1
name: ping
triggers: [{type: cron, cron: "0 * * * *"}]
steps:
  - id: ask
    bot: {name: pager, message: "Are you there?"}
    timeout: 300ms
`

// cronClock is the scheduler's clock; the test moves it and ticks by hand.
type cronClock struct{ now time.Time }

func (c *cronClock) Now() time.Time                       { return c.now }
func (c *cronClock) After(time.Duration) <-chan time.Time { return nil }

// TestCronBotStep: workflows the scheduler fires post their bot steps
// through the bot inbox (ADR 0052) and park without holding the engine's
// only run slot. One resumes when its delivery completes and hands the
// reply to the next step; the other fails at its deadline and cancels
// its delivery (Phase 22, criterion 8).
func TestCronBotStep(t *testing.T) {
	ctx := context.Background()
	cmds := make(chan string, 4)
	svc := engineService(t, 0, 0, func(c *docker.FakeContainer) docker.Behavior {
		cmds <- strings.Join(c.Spec.Cmd, " ")
		return docker.Behavior{}
	}, func(d *engine.Deps) {
		// The inbox is not started: the test plays the bots through the
		// store, whose ending transactions wake the parked runs.
		d.Bots = bots.NewInbox(bots.InboxOptions{Store: d.Store})
	})
	for _, name := range []string{"billing", "pager"} {
		if err := svc.store.CreateBot(ctx, &store.BotRow{Name: name, Profile: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, y := range []string{nightlyYAML, pingYAML} {
		if _, err := svc.ApplyWorkflow(ctx, y, "t"); err != nil {
			t.Fatal(err)
		}
	}
	clock := &cronClock{now: time.Date(2026, 1, 1, 2, 30, 0, 0, time.UTC)}
	sched := scheduler.New(scheduler.Options{Store: svc.store, Clock: clock, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	sched.SetSpecSource(svc)
	sched.SetEnqueuer(svc)
	if _, err := sched.Tick(ctx); err != nil { // first sight schedules, fires nothing
		t.Fatal(err)
	}
	clock.now = time.Date(2026, 1, 1, 3, 0, 5, 0, time.UTC)
	if _, err := sched.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	nightly, ping := cronRun(t, svc, "nightly"), cronRun(t, svc, "ping")

	// The engine runs one run at a time, so both posting means the first
	// to park gave its slot back.
	dn, dp := stepDelivery(t, svc, nightly.ID, "ask"), stepDelivery(t, svc, ping.ID, "ask")
	m, err := svc.store.GetBotMessage(ctx, dn.MessageID)
	if err != nil || m.Body != "Reconcile the invoices due 2026-01-01T03:00:00Z" || m.OriginKind != bots.OriginWorkflow ||
		m.OriginRef != nightly.ID+"/ask" || m.Actor != "run:"+nightly.ID {
		t.Fatalf("%+v %v", m, err)
	}
	if r, err := svc.store.GetRun(ctx, nightly.ID); err != nil || r.Status != store.RunWaiting || r.WakeAt != nil {
		t.Fatalf("without a timeout the run waits for its delivery only: %+v %v", r, err)
	}

	// Nobody answers the pager: the run fails at its deadline.
	if r := waitRun(t, svc, ping.ID); r.Status != store.RunFailed {
		t.Fatalf("%s %s", r.Status, r.Error)
	}
	if s, _ := svc.store.GetStepRun(ctx, ping.ID, "ask"); s.Error != "timed out after 300ms; delivery "+dp.ID+" cancelled" {
		t.Fatal(s.Error)
	}
	if d, _ := svc.store.GetBotDelivery(ctx, dp.ID); d.Status != store.DeliveryCancelled || d.Error != "the workflow step timed out after 300ms" {
		t.Fatalf("%+v", d)
	}

	// Billing answers: the nightly run resumes with the reply.
	answer(t, svc.store, dn, "12 invoices reconciled")
	r := waitRun(t, svc, nightly.ID)
	if r.Status != store.RunSucceeded {
		t.Fatalf("%s %s", r.Status, r.Error)
	}
	s, _ := svc.store.GetStepRun(ctx, nightly.ID, "ask")
	var out map[string]any
	if err := json.Unmarshal([]byte(s.OutputsJSON), &out); err != nil || out["reply"] != "12 invoices reconciled" || out["status"] != "completed" || out["delivery"] != dn.ID {
		t.Fatalf("%s %v", s.OutputsJSON, err)
	}
	if cmd := <-cmds; !strings.HasSuffix(cmd, "report 12 invoices reconciled") {
		t.Fatalf("%q", cmd)
	}
}

// cronRun is the one run the scheduler fired for workflow.
func cronRun(t *testing.T, svc *Service, workflow string) *RunInfo {
	t.Helper()
	runs, err := svc.ListRuns(context.Background(), workflow, "", 10)
	if err != nil || len(runs) != 1 || runs[0].TriggerKind != "cron" || runs[0].Actor != "scheduler" {
		t.Fatalf("%s runs: %+v %v", workflow, runs, err)
	}
	return runs[0]
}

// stepDelivery waits for a bot step to post, returning its delivery.
func stepDelivery(t *testing.T, svc *Service, runID, step string) *store.BotDelivery {
	t.Helper()
	ctx := context.Background()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s, err := svc.store.GetStepRun(ctx, runID, step)
		if err != nil {
			t.Fatal(err)
		}
		if s.BotDeliveryID != "" {
			d, err := svc.store.GetBotDelivery(ctx, s.BotDeliveryID)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
	}
	t.Fatalf("step %s of run %s never posted", step, runID)
	return nil
}

// answer plays the bot: it runs a turn on d and completes it with reply.
func answer(t *testing.T, st *store.Store, d *store.BotDelivery, reply string) {
	t.Helper()
	ctx := context.Background()
	c, err := st.ClaimBotTurn(ctx, d.BotID, store.BotClaimLimits{MaxThreads: 4, MaxMerge: 1, MaxBytes: 1 << 20})
	if err != nil || c.TurnID != d.ID {
		t.Fatalf("claim %+v %v", c, err)
	}
	if err := st.StartBotTurn(ctx, c.TurnID); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishBotTurn(ctx, store.BotTurnEnd{TurnID: c.TurnID, ThreadID: d.ThreadID, Status: store.DeliveryCompleted,
		Reply: &store.BotMessage{BotID: d.BotID, Body: reply, ReplyTo: d.MessageID}}); err != nil {
		t.Fatal(err)
	}
}
