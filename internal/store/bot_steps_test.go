package store

import (
	"context"
	"errors"
	"testing"
)

// Bot steps (ADR 0052): the post books its delivery on the step run in
// one transaction, a used idempotency key finds the same delivery, and
// every transaction that ends a delivery wakes the run parked on it.
func TestBotSteps(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		inboxClock(t)
		b := &BotRow{Name: "billing", Profile: "claude"}
		if err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		wf, _ := s.ApplyWorkflow(ctx, "nightly", "x", "{}", "a")
		run := &Run{WorkflowID: wf.ID, WorkflowName: wf.Name, WorkflowVersion: 1, TriggerKind: "manual"}
		if _, err := s.EnqueueRun(ctx, run, []StepInit{{StepID: "ask", Kind: "bot"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ClaimRun(ctx, "daemon"); err != nil {
			t.Fatal(err)
		}
		park := func() {
			t.Helper()
			if err := s.ParkRun(ctx, run.ID, nil); err != nil {
				t.Fatal(err)
			}
		}
		woken := func(how string) {
			t.Helper()
			r, err := s.GetRun(ctx, run.ID)
			if err != nil || r.Status != RunWaiting || r.WakeAt == nil {
				t.Fatalf("%s wakes the parked run: %+v %v", how, r, err)
			}
			if _, err := s.ClaimDueRun(ctx, "daemon"); err != nil {
				t.Fatal(err)
			}
		}
		stepPost := func(key, thread string) (*BotDelivery, error) {
			th := &BotThread{BotID: b.ID, Kind: BotThreadTask, Title: "nightly: ask", Key: thread, OpenedByKind: "workflow", OpenedByRef: run.ID + "/ask"}
			m := &BotMessage{BotID: b.ID, Role: BotMessageIn, Body: "reconcile", OriginKind: "workflow", OriginRef: run.ID + "/ask", Actor: "run:" + run.ID}
			d := &BotDelivery{}
			err := s.PostBotMessage(ctx, BotPost{Thread: th, Message: m, Delivery: d, IdempotencyKey: key, Step: &BotStepBooking{RunID: run.ID, StepID: "ask"}})
			return d, err
		}
		booked := func() string {
			t.Helper()
			st, err := s.GetStepRun(ctx, run.ID, "ask")
			if err != nil {
				t.Fatal(err)
			}
			return st.BotDeliveryID
		}
		count := func() int {
			t.Helper()
			ds, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{BotID: b.ID})
			if err != nil {
				t.Fatal(err)
			}
			return len(ds)
		}

		// The post is booked on the step; the same key finds it again.
		d1, err := stepPost("bot:"+run.ID+":ask:1", "")
		if err != nil || booked() != d1.ID || d1.Status != DeliveryQueued {
			t.Fatalf("booked %q, posted %+v %v", booked(), d1, err)
		}
		again, err := stepPost("bot:"+run.ID+":ask:1", "")
		if err != nil || again.ID != d1.ID || again.ThreadID != d1.ThreadID || count() != 1 {
			t.Fatalf("a used key posts nothing new: %+v %v (%d deliveries)", again, err, count())
		}
		// A step that does not exist stores nothing.
		th := &BotThread{BotID: b.ID, Kind: BotThreadTask, Title: "x"}
		m := &BotMessage{BotID: b.ID, Role: BotMessageIn, Body: "x", OriginKind: "workflow", OriginRef: run.ID + "/nope"}
		err = s.PostBotMessage(ctx, BotPost{Thread: th, Message: m, Delivery: &BotDelivery{}, IdempotencyKey: "bot:x", Step: &BotStepBooking{RunID: run.ID, StepID: "nope"}})
		if !errors.Is(err, ErrNotFound) || count() != 1 {
			t.Fatalf("booking a missing step: %v (%d deliveries)", err, count())
		}

		// Cancelling the queued delivery wakes the run.
		park()
		if err := s.CancelQueuedBotDelivery(ctx, d1.ID, "timed out"); err != nil {
			t.Fatal(err)
		}
		woken("a cancel")

		// A turn's end wakes it, with the delivery's reply.
		d2, err := stepPost("bot:"+run.ID+":ask:2", "nightly/invoices")
		if err != nil || booked() != d2.ID {
			t.Fatal(err)
		}
		park()
		c, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{MaxThreads: 2, MaxMerge: 20, MaxBytes: 1 << 20})
		if err != nil || c.TurnID != d2.ID {
			t.Fatalf("claim %+v %v", c, err)
		}
		if r, _ := s.GetRun(ctx, run.ID); r.WakeAt != nil {
			t.Fatal("a claim is no end")
		}
		reply := &BotMessage{BotID: b.ID, Body: "done", ReplyTo: d2.MessageID}
		if err := s.FinishBotTurn(ctx, BotTurnEnd{TurnID: c.TurnID, ThreadID: d2.ThreadID, Status: DeliveryCompleted, Reply: reply}); err != nil {
			t.Fatal(err)
		}
		woken("a turn's end")
		if d, _ := s.GetBotDelivery(ctx, d2.ID); d.Status != DeliveryCompleted || d.ReplyMessageID != reply.ID {
			t.Fatalf("%+v", d)
		}

		// So do a restart's interruption, closing the thread, archiving
		// and deleting the bot.
		d3, _ := stepPost("bot:"+run.ID+":ask:3", "nightly/invoices")
		if d3.ThreadID != d2.ThreadID {
			t.Fatal("a keyed step continues its thread")
		}
		park()
		if _, err := s.ClaimBotTurn(ctx, b.ID, BotClaimLimits{MaxThreads: 2, MaxMerge: 20, MaxBytes: 1 << 20}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.InterruptBotDeliveries(ctx, "restart"); err != nil {
			t.Fatal(err)
		}
		woken("an interruption")

		d4, _ := stepPost("bot:"+run.ID+":ask:4", "nightly/invoices")
		park()
		if err := s.CloseBotThread(ctx, d4.ThreadID, "closed"); err != nil {
			t.Fatal(err)
		}
		woken("closing the thread")

		_, _ = stepPost("bot:"+run.ID+":ask:5", "")
		park()
		if err := s.SetBotStatus(ctx, b.ID, BotArchived, BotActive); err != nil {
			t.Fatal(err)
		}
		woken("archiving")

		d6, _ := stepPost("bot:"+run.ID+":ask:6", "")
		park()
		if err := s.DeleteBot(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		woken("deleting the bot")
		if _, err := s.GetBotDelivery(ctx, d6.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("the delivery went with its bot: %v", err)
		}
	})
}

// A post that loses a race to open the same keyed thread is ErrConflict,
// and stores nothing; posting again succeeds.
func TestBotPostRace(t *testing.T) {
	s := sqliteStore(t)
	ctx := context.Background()
	b := &BotRow{Name: "billing", Profile: "claude"}
	if err := s.CreateBot(ctx, b); err != nil {
		t.Fatal(err)
	}
	// The trigger plays the other run: it opens the keyed thread just
	// before this post's insert.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER race BEFORE INSERT ON bot_threads WHEN NEW.thread_key = 'wf/race' BEGIN
		INSERT INTO bot_threads (id, bot_id, kind, title, thread_key, opened_by_kind, opened_by_ref, conversation_id, status, created_at, last_activity_at)
		VALUES ('t_other', NEW.bot_id, 'task', 'other', NEW.thread_key, 'workflow', 'r/x', '', 'open', NEW.created_at, NEW.created_at); END`); err != nil {
		t.Fatal(err)
	}
	p := func() error {
		th := &BotThread{BotID: b.ID, Kind: BotThreadTask, Title: "wf / race", Key: "wf/race"}
		m := &BotMessage{BotID: b.ID, Role: BotMessageIn, Body: "x", OriginKind: "workflow", OriginRef: "r/x"}
		return s.PostBotMessage(ctx, BotPost{Thread: th, Message: m, Delivery: &BotDelivery{}})
	}
	if err := p(); !errors.Is(err, ErrConflict) {
		t.Fatalf("a lost race: %v", err)
	}
	if ths, _ := s.ListBotThreads(ctx, b.ID, true); len(ths) != 1 {
		t.Fatalf("only the main thread: %+v", ths)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER race`); err != nil {
		t.Fatal(err)
	}
	if err := p(); err != nil {
		t.Fatal(err)
	}
}
