package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"icaro/internal/container/docker"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

// storeBots posts bot steps' messages straight into the store, the way
// the bot inbox does (ADR 0052): the key, the thread and the booking in
// one transaction. The test plays the bot, ending deliveries through the
// store, whose ending transactions wake the parked run.
type storeBots struct {
	st      *store.Store
	err     error
	cancels chan string // "<delivery> <reason>"
}

func (b *storeBots) PostStep(ctx context.Context, p workflow.BotStepPost) (string, error) {
	if b.err != nil {
		return "", b.err
	}
	bot, err := b.st.GetBot(ctx, p.Bot)
	if err != nil {
		return "", err
	}
	if bot.Status != store.BotActive {
		return "", errors.New("bot " + bot.Name + " is " + bot.Status)
	}
	ref := p.RunID + "/" + p.StepID
	th := &store.BotThread{BotID: bot.ID, Kind: store.BotThreadTask, Title: p.Workflow + " / " + p.StepID, OpenedByKind: "workflow", OpenedByRef: ref}
	if p.Thread != "" {
		th.Key = p.Workflow + "/" + p.Thread
	}
	m := &store.BotMessage{BotID: bot.ID, Role: store.BotMessageIn, Body: p.Message, OriginKind: "workflow", OriginRef: ref, Actor: "run:" + p.RunID}
	d := &store.BotDelivery{}
	err = b.st.PostBotMessage(ctx, store.BotPost{Thread: th, Message: m, Delivery: d, IdempotencyKey: p.IdempotencyKey,
		Step: &store.BotStepBooking{RunID: p.RunID, StepID: p.StepID}})
	return d.ID, err
}

func (b *storeBots) CancelStep(ctx context.Context, id, reason string) error {
	b.cancels <- id + " " + reason
	if err := b.st.CancelQueuedBotDelivery(ctx, id, reason); err != nil && !errors.Is(err, store.ErrConflict) {
		return err
	}
	return errors.New("the inbox is gone") // logged, never fatal
}

// cancelled returns the next cancel the engine asked for.
func (b *storeBots) cancelled(t *testing.T) string {
	t.Helper()
	select {
	case c := <-b.cancels:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("no delivery was cancelled")
		return ""
	}
}

func (f *fixture) bots(names ...string) *storeBots {
	f.t.Helper()
	for _, n := range names {
		if err := f.st.CreateBot(f.ctx, &store.BotRow{Name: n, Profile: "claude"}); err != nil {
			f.t.Fatal(err)
		}
	}
	b := &storeBots{st: f.st, cancels: make(chan string, 16)}
	f.deps.Bots = b
	return b
}

// delivery waits for a bot step's attempt to post, returning its delivery.
func (f *fixture) delivery(runID, step string, attempt int) *store.BotDelivery {
	f.t.Helper()
	row := f.waitStep(runID, step, func(r *store.StepRun) bool { return r.Attempt == attempt && r.BotDeliveryID != "" })
	d, err := f.st.GetBotDelivery(f.ctx, row.BotDeliveryID)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

// reply plays the bot: it runs a turn on d and ends it with status.
func (f *fixture) reply(d *store.BotDelivery, status, text string) {
	f.t.Helper()
	c, err := f.st.ClaimBotTurn(f.ctx, d.BotID, store.BotClaimLimits{MaxThreads: 4, MaxMerge: 1, MaxBytes: 1 << 20})
	if err != nil || c.TurnID != d.ID {
		f.t.Fatalf("claim %+v %v", c, err)
	}
	if err := f.st.StartBotTurn(f.ctx, c.TurnID); err != nil {
		f.t.Fatal(err)
	}
	end := store.BotTurnEnd{TurnID: c.TurnID, ThreadID: d.ThreadID, Status: status}
	if text != "" {
		end.Reply = &store.BotMessage{BotID: d.BotID, Body: text, ReplyTo: d.MessageID}
	}
	if status != store.DeliveryCompleted {
		end.Error = "the agent said no"
	}
	if err := f.st.FinishBotTurn(f.ctx, end); err != nil {
		f.t.Fatal(err)
	}
}

const botStepYAML = `
version: 1
name: nightly
env: {VENDOR: acme}
steps:
  - id: ask
    bot:
      name: billing
      thread: invoices
      message: "Reconcile ${{ env.VENDOR }} for ${{ trigger.who }}"
  - id: report
    needs: [ask]
    image: img
    command: "report ${{ steps.ask.outputs.status }} ${{ steps.ask.outputs.delivery }} ${{ steps.ask.outputs.reply }}"
`

// The run parks without a slot while the bot works, the delivery's end
// wakes it, and the step's outputs are the reply, status and delivery.
func TestBotStepParksAndResumes(t *testing.T) {
	f := newFixture(t)
	f.cfg.MaxRuns = 1
	f.bots("billing")
	run := f.enqueue(botStepYAML, map[string]any{"who": "ana"})
	_, stop := f.start()
	defer stop()

	d := f.delivery(run.ID, "ask", 1)
	if r := f.wait(run.ID, store.RunWaiting); r.WakeAt != nil {
		t.Fatalf("without a timeout the run waits for the delivery only: %v", r.WakeAt)
	}
	// Another run takes the only slot meanwhile.
	other := f.enqueue("version: 1\nname: other\nsteps:\n  - id: work\n    image: img\n", nil)
	f.wait(other.ID, store.RunSucceeded)

	m, err := f.st.GetBotMessage(f.ctx, d.MessageID)
	if err != nil || m.Body != "Reconcile acme for ana" || m.OriginKind != "workflow" || m.OriginRef != run.ID+"/ask" || m.Actor != "run:"+run.ID {
		t.Fatalf("%+v %v", m, err)
	}
	th, _ := f.st.GetBotThread(f.ctx, d.ThreadID)
	if th.Key != "nightly/invoices" || th.OpenedByRef != run.ID+"/ask" {
		t.Fatalf("%+v", th)
	}
	var key string
	if err := f.st.DB().QueryRow(`SELECT idempotency_key FROM bot_deliveries WHERE id = ?`, d.ID).Scan(&key); err != nil || key != "bot:"+run.ID+":ask:1" {
		t.Fatalf("key %q %v", key, err)
	}

	f.reply(d, store.DeliveryCompleted, "all 12 invoices reconciled")
	got := f.wait(run.ID, store.RunSucceeded, store.RunFailed)
	if got.Status != store.RunSucceeded {
		t.Fatalf("%s %s %s", got.Status, got.Error, f.dump(run.ID))
	}
	out := f.outputs(run.ID, "ask")
	if out["reply"] != "all 12 invoices reconciled" || out["status"] != "completed" || out["delivery"] != d.ID {
		t.Fatal(out)
	}
	report := f.containersForStep("report")[0]
	if cmd := strings.Join(report.Spec.Cmd, " "); !strings.Contains(cmd, "report completed "+d.ID+" all 12 invoices reconciled") {
		t.Fatalf("%q", cmd)
	}
	st := f.step(run.ID, "ask")
	logs, _ := os.ReadFile(st.LogPath)
	if !strings.Contains(string(logs), "message to bot billing (attempt 1): delivery "+d.ID) || !strings.Contains(string(logs), "delivery "+d.ID+" completed") {
		t.Fatalf("log %q", logs)
	}
}

// A delivery that does not complete fails the attempt; retry posts a new
// message under a new key, and without retries left the step fails.
func TestBotStepRetryAndFailure(t *testing.T) {
	f := newFixture(t)
	f.bots("billing")
	run := f.enqueue(`
version: 1
name: flaky
steps:
  - id: ask
    bot: {name: billing, message: "try"}
    retry: 1
  - id: after
    needs: [ask]
    image: img
`, nil)
	_, stop := f.start()
	defer stop()

	d1 := f.delivery(run.ID, "ask", 1)
	f.reply(d1, store.DeliveryFailed, "")
	d2 := f.delivery(run.ID, "ask", 2)
	if d2.ID == d1.ID || d2.ThreadID == d1.ThreadID {
		t.Fatal("each attempt without a thread key posts to a new thread")
	}
	if s := f.step(run.ID, "ask"); s.Error != "attempt 1 failed: delivery "+d1.ID+" failed: the agent said no; retrying" {
		t.Fatal(s.Error)
	}
	// A reply is not needed to complete, and cancelling ends it too.
	if err := f.st.CancelQueuedBotDelivery(f.ctx, d2.ID, "cancelled by ana"); err != nil {
		t.Fatal(err)
	}
	got := f.wait(run.ID, store.RunFailed, store.RunSucceeded)
	if got.Status != store.RunFailed {
		t.Fatal(got.Status)
	}
	if s := f.step(run.ID, "ask"); s.Status != store.StepFailed || s.Error != "delivery "+d2.ID+" cancelled: cancelled by ana" || s.Attempt != 2 {
		t.Fatalf("%+v", s)
	}
	if s := f.step(run.ID, "after"); s.Status != store.StepSkipped {
		t.Fatal(s.Status)
	}
	first, _ := os.ReadFile(f.engineLog(run.ID, "ask", 1))
	if !strings.Contains(string(first), "error: delivery "+d1.ID+" failed") {
		t.Fatalf("%q", first)
	}
}

// The timeout is a deadline: the run wakes at it, cancels the delivery
// and fails the step.
func TestBotStepTimeout(t *testing.T) {
	f := newFixture(t)
	b := f.bots("billing")
	run := f.enqueue("version: 1\nname: slow\nsteps:\n  - id: ask\n    bot: {name: billing, message: x}\n    timeout: 300ms\n", nil)
	_, stop := f.start()
	defer stop()
	d := f.delivery(run.ID, "ask", 1)
	if r := f.wait(run.ID, store.RunWaiting); r.WakeAt == nil {
		t.Fatal("a parked run with a deadline wakes at it")
	}
	got := f.wait(run.ID, store.RunFailed, store.RunSucceeded)
	if got.Status != store.RunFailed {
		t.Fatal(got.Status)
	}
	if c := b.cancelled(t); c != d.ID+" the workflow step timed out after 300ms" {
		t.Fatal(c)
	}
	if s := f.step(run.ID, "ask"); s.Error != "timed out after 300ms; delivery "+d.ID+" cancelled" {
		t.Fatal(s.Error)
	}
	if d, _ := f.st.GetBotDelivery(f.ctx, d.ID); d.Status != store.DeliveryCancelled || d.Error != "the workflow step timed out after 300ms" {
		t.Fatalf("%+v", d)
	}
}

// Cancelling the run cancels a waiting bot step's delivery, whether the
// run is parked or still running another step.
func TestBotStepRunCancelled(t *testing.T) {
	f := newFixture(t)
	b := f.bots("billing")
	f.docker.OnStart = func(*docker.FakeContainer) docker.Behavior { return docker.Behavior{Duration: time.Hour} }
	busy := f.enqueue("version: 1\nname: busy\nsteps:\n  - id: ask\n    bot: {name: billing, message: x}\n  - id: slow\n    image: img\n", nil)
	_, stop := f.start()
	defer stop()
	d := f.delivery(busy.ID, "ask", 1)
	f.waitStatus(busy.ID, "slow", store.StepRunning)
	if _, err := f.st.RequestCancel(f.ctx, busy.ID); err != nil {
		t.Fatal(err)
	}
	f.wait(busy.ID, store.RunCancelled)
	if c := b.cancelled(t); c != d.ID+" the workflow run was cancelled" {
		t.Fatal(c)
	}

	run := f.enqueue("version: 1\nname: slow\nsteps:\n  - id: ask\n    bot: {name: billing, message: x}\n", nil)
	d = f.delivery(run.ID, "ask", 1)
	f.wait(run.ID, store.RunWaiting)
	if _, err := f.st.RequestCancel(f.ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	f.wait(run.ID, store.RunCancelled)
	if c := b.cancelled(t); c != d.ID+" the workflow run ended cancelled" {
		t.Fatal(c)
	}
	if d, _ := f.st.GetBotDelivery(f.ctx, d.ID); d.Status != store.DeliveryCancelled {
		t.Fatal(d.Status)
	}
	if s := f.step(run.ID, "ask"); s.Status != store.StepCancelled {
		t.Fatal(s.Status)
	}
}

// A refused post, a message that does not render, and no inbox fail the
// step at start; a delivery gone with its bot fails it when the run wakes.
func TestBotStepFailures(t *testing.T) {
	f := newFixture(t)
	b := f.bots("billing", "paused")
	paused, _ := f.st.GetBot(f.ctx, "paused")
	if err := f.st.SetBotStatus(f.ctx, paused.ID, store.BotPaused, store.BotActive); err != nil {
		t.Fatal(err)
	}
	run := f.enqueue(`
version: 1
name: broken
steps:
  - id: paused
    bot: {name: paused, message: x}
  - id: unrendered
    bot: {name: billing, message: "${{ trigger.missing }}"}
  - id: deleted
    bot: {name: billing, message: x}
`, nil)
	_, stop := f.start()
	defer stop()
	f.waitStatus(run.ID, "paused", store.StepFailed)
	if s := f.step(run.ID, "paused"); s.Error != "bot paused is paused" {
		t.Fatal(s.Error)
	}
	f.waitStatus(run.ID, "unrendered", store.StepFailed)
	if s := f.step(run.ID, "unrendered"); !strings.HasPrefix(s.Error, "message: ") {
		t.Fatal(s.Error)
	}
	d := f.delivery(run.ID, "deleted", 1)
	f.wait(run.ID, store.RunWaiting)
	bot, _ := f.st.GetBot(f.ctx, "billing")
	if err := f.st.DeleteBot(f.ctx, bot.ID); err != nil {
		t.Fatal(err)
	}
	f.wait(run.ID, store.RunFailed)
	if s := f.step(run.ID, "deleted"); s.Error != "delivery "+d.ID+" is gone: bot billing was deleted" {
		t.Fatal(s.Error)
	}
	stop()

	// Without an inbox, or when the inbox refuses, the step fails at start.
	for _, c := range []struct {
		bots BotStepsOrNil
		want string
	}{
		{nil, "no bot inbox is configured; cannot message bot billing"},
		{&storeBots{st: f.st, err: errors.New("inbox down")}, "inbox down"},
	} {
		f.deps.Bots = c.bots
		run := f.enqueue("version: 1\nname: off\nsteps:\n  - id: ask\n    bot: {name: billing, message: x}\n", nil)
		_, stop := f.start()
		f.wait(run.ID, store.RunFailed)
		if s := f.step(run.ID, "ask"); s.Error != c.want {
			t.Fatal(s.Error)
		}
		stop()
	}
	_ = b
}

// BotStepsOrNil lets a table hold a nil inbox.
type BotStepsOrNil = workflow.BotSteps

// A restart after the post but before the step's bookkeeping posts again
// under the same key, and finds the same delivery.
func TestBotStepRestartFindsItsDelivery(t *testing.T) {
	f := newFixture(t)
	f.bots("billing")
	run := f.enqueue("version: 1\nname: crash\nsteps:\n  - id: ask\n    bot: {name: billing, message: x}\n", nil)
	// The previous daemon posted attempt 1 and stopped before recording it
	// on the step's row in memory: the row is waiting with no delivery.
	if _, err := f.st.ClaimRun(f.ctx, RunnerID); err != nil {
		t.Fatal(err)
	}
	prev, err := f.deps.Bots.PostStep(f.ctx, workflow.BotStepPost{Bot: "billing", Workflow: "crash", RunID: run.ID, StepID: "ask",
		Message: "x", IdempotencyKey: "bot:" + run.ID + ":ask:1"})
	if err != nil {
		t.Fatal(err)
	}
	row := f.step(run.ID, "ask")
	now := time.Now()
	row.Status, row.Attempt, row.StartedAt, row.BotDeliveryID = store.StepWaiting, 1, &now, ""
	if err := f.st.UpdateStepRun(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ParkRun(f.ctx, run.ID, &now); err != nil {
		t.Fatal(err)
	}
	_, stop := f.start()
	defer stop()
	d := f.delivery(run.ID, "ask", 1)
	if d.ID != prev {
		t.Fatalf("posted %s again as %s", prev, d.ID)
	}
	f.reply(d, store.DeliveryCompleted, "")
	f.wait(run.ID, store.RunSucceeded)
	if out := f.outputs(run.ID, "ask"); out["reply"] != "" || out["status"] != "completed" {
		t.Fatal(out)
	}
}

func TestCapText(t *testing.T) {
	if capText("héllo", 2) != "h" || capText("héllo", 3) != "hé" || capText("abc", 3) != "abc" {
		t.Fatal(capText("héllo", 2), capText("héllo", 3))
	}
}

// What the scheduler does not reach in a normal run: a delivery not yet
// posted or gone, a store that cannot load the delivery or its reply, and
// cancelling with no inbox.
func TestBotStepEdges(t *testing.T) {
	f := newFixture(t)
	f.bots("billing")
	const y = "version: 1\nname: edges\nsteps:\n  - id: ask\n    bot: {name: billing, message: x}\n"
	run := f.enqueue(y, nil)
	spec, _, _ := workflow.Parse([]byte(y), workflow.Options{})
	e := New(f.cfg, f.deps)
	row := f.step(run.ID, "ask")
	rx := &runExec{e: e, run: run, spec: spec, rows: map[string]*store.StepRun{"ask": row}}
	if rx.botEnded(f.ctx, "ask") {
		t.Fatal("no delivery yet")
	}
	row.BotDeliveryID = "d_gone"
	if !rx.botEnded(f.ctx, "ask") {
		t.Fatal("a delivery gone with its bot has ended")
	}

	// A completed delivery whose reply is gone fails the step.
	id, err := f.deps.Bots.PostStep(f.ctx, workflow.BotStepPost{Bot: "billing", Workflow: "edges", RunID: run.ID, StepID: "ask", Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := f.st.GetBotDelivery(f.ctx, id)
	f.reply(d, store.DeliveryCompleted, "gone soon")
	d, _ = f.st.GetBotDelivery(f.ctx, id)
	if _, err := f.st.DB().Exec(`DELETE FROM bot_messages WHERE id = ?`, d.ReplyMessageID); err != nil {
		t.Fatal(err)
	}
	row.BotDeliveryID, row.Attempt = id, 1
	if !rx.botEnded(f.ctx, "ask") {
		t.Fatal("completed")
	}
	if settled, _ := rx.checkBot(f.ctx, spec.Step("ask")); !settled || row.Status != store.StepFailed || !strings.HasPrefix(row.Error, "load reply: ") {
		t.Fatalf("%v %+v", settled, row)
	}

	// A store that cannot load the delivery fails the step too.
	if _, err := f.st.DB().Exec(`ALTER TABLE bot_deliveries RENAME TO hidden`); err != nil {
		t.Fatal(err)
	}
	if rx.botEnded(f.ctx, "ask") {
		t.Fatal("unknown is not ended")
	}
	if settled, _ := rx.checkBot(f.ctx, spec.Step("ask")); !settled || !strings.HasPrefix(row.Error, "load delivery: ") {
		t.Fatalf("%v %+v", settled, row)
	}

	// With no inbox there is nothing to cancel.
	e.d.Bots = nil
	e.cancelDelivery(f.ctx, run.ID, "ask", id, "why")
}
