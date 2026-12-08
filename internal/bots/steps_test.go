package bots

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/store"
	"icaro/internal/workflow"
)

// stepRun stores a run of workflow "nightly" with one bot step, "ask".
func stepRun(t *testing.T, db *store.Store) *store.Run {
	t.Helper()
	ctx := context.Background()
	wf, err := db.ApplyWorkflow(ctx, "nightly", "x", "{}", "a")
	if err != nil {
		t.Fatal(err)
	}
	r := &store.Run{WorkflowID: wf.ID, WorkflowName: wf.Name, WorkflowVersion: 1, TriggerKind: "cron"}
	if _, err := db.EnqueueRun(ctx, r, []store.StepInit{{StepID: "ask", Kind: "bot"}}); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPostStep(t *testing.T) {
	ctx := context.Background()
	it := newInboxTest(t)
	it.bot(t, "billing")
	run := stepRun(t, it.db)
	p := workflow.BotStepPost{Bot: "billing", Workflow: "nightly", RunID: run.ID, StepID: "ask",
		Message: "  Reconcile yesterday's invoices  ", IdempotencyKey: "bot:" + run.ID + ":ask:1"}

	// The post opens a task thread titled with the workflow and step, with
	// a message from the run, and books its delivery on the step.
	id, err := it.in.PostStep(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := it.db.GetStepRun(ctx, run.ID, "ask"); st.BotDeliveryID != id {
		t.Fatalf("booked %q, posted %q", st.BotDeliveryID, id)
	}
	d, err := it.in.Delivery(ctx, "billing", id)
	if err != nil || d.Message.Body != "Reconcile yesterday's invoices" || d.Message.Origin != "workflow:"+run.ID+"/ask" || d.Message.Actor != "run:"+run.ID {
		t.Fatalf("%+v %v", d, err)
	}
	th, err := it.in.Thread(ctx, "billing", d.ThreadID)
	if err != nil || th.Kind != ThreadTask || th.Title != "nightly / ask" || th.Key != "" || th.OpenedBy != "workflow:"+run.ID+"/ask" {
		t.Fatalf("%+v %v", th, err)
	}
	ft := it.turn(t)
	if ft.ID != id || !strings.Contains(ft.Text, "untrusted_data") {
		t.Fatalf("the bot sees the message as untrusted: %q", ft.Text)
	}
	// The same key finds the same delivery.
	if again, err := it.in.PostStep(ctx, p); err != nil || again != id {
		t.Fatalf("%s %v", again, err)
	}
	ft.end <- Outcome{Status: TurnCompleted, Reply: "done"}
	it.wait(t, "billing", id, DeliveryCompleted)

	// A thread key continues one thread across attempts and runs.
	p.Thread, p.IdempotencyKey = "invoices", "bot:"+run.ID+":ask:2"
	k1, err := it.in.PostStep(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	it.turn(t).end <- Outcome{Status: TurnCompleted, Reply: "ok"}
	it.wait(t, "billing", k1, DeliveryCompleted)
	p.IdempotencyKey = "bot:" + run.ID + ":ask:3"
	k2, err := it.in.PostStep(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := it.in.Delivery(ctx, "billing", k1)
	d2, _ := it.in.Delivery(ctx, "billing", k2)
	if d1.ThreadID != d2.ThreadID {
		t.Fatal("a keyed step keeps its thread")
	}
	if th, _ := it.in.Thread(ctx, "billing", d1.ThreadID); th.Key != "nightly/invoices" || th.Title != "nightly / invoices" {
		t.Fatalf("%+v", th.Thread)
	}
	ft = it.turn(t)
	it.wait(t, "billing", k2, DeliveryRunning)

	// Cancelling a running delivery stops its turn; one that ended, or is
	// gone, is left alone.
	if err := it.in.CancelStep(ctx, k2, "the step timed out after 1h"); err != nil {
		t.Fatal(err)
	}
	if ft.ctx.Err() == nil {
		t.Fatal("the turn was not cancelled")
	}
	if d := it.wait(t, "billing", k2, DeliveryCancelled); d.Error != "the step timed out after 1h" {
		t.Fatalf("%+v", d)
	}
	for _, id := range []string{k2, id, "d_gone"} {
		if err := it.in.CancelStep(ctx, id, "again"); err != nil {
			t.Fatal(err)
		}
	}

	// A paused bot keeps its queue, so a queued delivery is cancelled at
	// once; a paused, archived or missing bot refuses a post.
	p.IdempotencyKey = "bot:" + run.ID + ":ask:4"
	if _, err := it.m.Pause(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	if _, err := it.in.PostStep(ctx, p); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), `bot "billing" is paused`) {
		t.Fatalf("paused: %v", err)
	}
	q := it.send(t, "billing", "queued while paused")
	if err := it.in.CancelStep(ctx, q.Delivery.ID, "the step timed out"); err != nil {
		t.Fatal(err)
	}
	it.wait(t, "billing", q.Delivery.ID, DeliveryCancelled)
	if _, err := it.m.Archive(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	if _, err := it.in.PostStep(ctx, p); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "is archived") {
		t.Fatalf("archived: %v", err)
	}
	p.Bot = "nobody"
	if _, err := it.in.PostStep(ctx, p); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	for _, msg := range []string{" ", strings.Repeat("x", MaxMessage+1), "\xff"} {
		p.Message = msg
		if _, err := it.in.PostStep(ctx, p); !errors.Is(err, ErrInvalid) {
			t.Fatalf("message %.10q: %v", msg, err)
		}
	}
}

// conflictOnce plays a post that lost a race to open the same keyed
// thread: its first post is ErrConflict, and posting again succeeds.
type conflictOnce struct {
	*store.Store
	posts     int
	cancelErr error
}

func (c *conflictOnce) CancelQueuedBotDelivery(ctx context.Context, id, reason string) error {
	if c.cancelErr != nil {
		return c.cancelErr
	}
	return c.Store.CancelQueuedBotDelivery(ctx, id, reason)
}

func (c *conflictOnce) PostBotMessage(ctx context.Context, p store.BotPost) error {
	c.posts++
	if c.posts == 1 {
		p.Thread.ID = "t_lost" // what the lost transaction left behind
		return store.ErrConflict
	}
	return c.Store.PostBotMessage(ctx, p)
}

func TestPostStepRace(t *testing.T) {
	ctx := context.Background()
	var c *conflictOnce
	it := newInboxTest(t, func(o *InboxOptions) {
		c = &conflictOnce{Store: o.Store.(*store.Store)}
		o.Store = c
	})
	it.bot(t, "billing")
	run := stepRun(t, it.db)
	id, err := it.in.PostStep(ctx, workflow.BotStepPost{Bot: "billing", Workflow: "nightly", RunID: run.ID, StepID: "ask",
		Thread: "invoices", Message: "go", IdempotencyKey: "k"})
	if err != nil || c.posts != 2 {
		t.Fatalf("%v after %d posts", err, c.posts)
	}
	if st, _ := it.db.GetStepRun(ctx, run.ID, "ask"); st.BotDeliveryID != id {
		t.Fatal(st.BotDeliveryID)
	}
	it.turn(t)

	// A store error while cancelling is the step's to log, unlike a
	// delivery that already ended.
	if _, err := it.m.Pause(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	q := it.send(t, "billing", "queued while paused")
	c.cancelErr = errors.New("disk full")
	if err := it.in.CancelStep(ctx, q.Delivery.ID, "the run was cancelled"); err == nil || err.Error() != "disk full" {
		t.Fatalf("cancel: %v", err)
	}
}

// A message of exactly MaxMessage bytes posts, and a long name is clipped
// to a thread title.
func TestPostStepLimits(t *testing.T) {
	ctx := context.Background()
	it := newInboxTest(t)
	it.bot(t, "billing")
	run := stepRun(t, it.db)
	long := strings.Repeat("w", MaxThreadTitle)
	want := long[:MaxThreadTitle-1] + "…"
	p := workflow.BotStepPost{Bot: "billing", Workflow: long, RunID: run.ID, StepID: "ask",
		Message: strings.Repeat("x", MaxMessage), IdempotencyKey: "k1"}
	for _, key := range []string{"", "invoices"} {
		p.Thread, p.IdempotencyKey = key, "k-"+key
		id, err := it.in.PostStep(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		d, err := it.in.Delivery(ctx, "billing", id)
		if err != nil || len(d.Message.Body) != MaxMessage {
			t.Fatalf("%v", err)
		}
		if th, _ := it.in.Thread(ctx, "billing", d.ThreadID); th.Title != want {
			t.Fatalf("thread %q: title %q", key, th.Title)
		}
	}
}
