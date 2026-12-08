package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"icaro/internal/expr"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

// Bot steps (ADR 0052) post a message to a bot and wait for its reply.
// Like a call step, a bot step is a pause step: the scheduler starts it by
// posting the message, looks at the delivery on every pass, and parks the
// run while it waits, so the run holds no slot. The delivery's end wakes
// the run in the transaction that records it.

// startBot starts attempt n of a bot step: it renders the message and
// posts it, and the store books the delivery on the step in the same
// transaction. The idempotency key makes a restart between the post and
// the step's own bookkeeping find the same delivery, never a second one.
func (rx *runExec) startBot(ctx context.Context, st *workflow.StepSpec, attempt int) {
	row := rx.rows[st.ID]
	now := time.Now()
	row.Status, row.Attempt, row.StartedAt, row.FinishedAt = store.StepWaiting, attempt, &now, nil
	row.LogPath, row.BotDeliveryID = rx.e.logPath(rx.run.ID, st.ID, attempt), ""
	fail := func(msg string) {
		rx.callLog(ctx, row, "error: "+msg)
		rx.finishStep(ctx, row, store.StepFailed, nil, msg)
	}
	if rx.e.d.Bots == nil {
		fail("no bot inbox is configured; cannot message bot " + st.Bot.Name)
		return
	}
	env := rx.baseEnv(attempt)
	env["steps"] = rx.stepsEnv()
	delete(env, "secrets") // the message is stored in the bot's thread
	msg, err := expr.RenderString(st.Bot.Message, env)
	if err != nil {
		fail("message: " + err.Error())
		return
	}
	id, err := rx.e.d.Bots.PostStep(ctx, workflow.BotStepPost{
		Bot: st.Bot.Name, Workflow: rx.run.WorkflowName, RunID: rx.run.ID, StepID: st.ID, Thread: st.Bot.Thread,
		Message: rx.redact.RedactString(msg), IdempotencyKey: fmt.Sprintf("bot:%s:%s:%d", rx.run.ID, st.ID, attempt),
	})
	if err != nil {
		fail(err.Error())
		return
	}
	row.BotDeliveryID = id
	rx.callLog(ctx, row, fmt.Sprintf("message to bot %s (attempt %d): delivery %s", st.Bot.Name, attempt, id))
	rx.persist(ctx, row)
}

// checkBot settles a bot step whose delivery ended, and enforces its
// timeout. Otherwise it returns the deadline, if any.
func (rx *runExec) checkBot(ctx context.Context, st *workflow.StepSpec) (settled bool, due *time.Time) {
	row := rx.rows[st.ID]
	if row.BotDeliveryID == "" {
		// The attempt never reached its post (a restart in between):
		// post again under the same key.
		rx.startBot(ctx, st, max(row.Attempt, 1))
		return true, nil
	}
	d, err := rx.e.d.Store.GetBotDelivery(ctx, row.BotDeliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return rx.botAttemptFailed(ctx, st, fmt.Sprintf("delivery %s is gone: bot %s was deleted", row.BotDeliveryID, st.Bot.Name)), nil
	}
	if err != nil {
		rx.finishStep(ctx, row, store.StepFailed, nil, "load delivery: "+err.Error())
		return true, nil
	}
	switch d.Status {
	case store.DeliveryCompleted:
		reply := ""
		if d.ReplyMessageID != "" {
			m, err := rx.e.d.Store.GetBotMessage(ctx, d.ReplyMessageID)
			if err != nil {
				rx.finishStep(ctx, row, store.StepFailed, nil, "load reply: "+err.Error())
				return true, nil
			}
			reply = capText(rx.redact.RedactString(m.Body), rx.e.cfg.OutputLimit)
		}
		rx.callLog(ctx, row, fmt.Sprintf("delivery %s completed", d.ID))
		rx.finishStep(ctx, row, store.StepSucceeded, map[string]any{"reply": reply, "status": d.Status, "delivery": d.ID}, "")
		return true, nil
	case store.DeliveryFailed, store.DeliveryInterrupted, store.DeliveryCancelled:
		msg := fmt.Sprintf("delivery %s %s", d.ID, d.Status)
		if d.Error != "" {
			msg += ": " + d.Error
		}
		return rx.botAttemptFailed(ctx, st, msg), nil
	}
	if st.Timeout == "" || row.StartedAt == nil {
		return false, nil
	}
	timeout, _ := time.ParseDuration(st.Timeout) // validated
	deadline := row.StartedAt.Add(timeout)
	if time.Now().Before(deadline) {
		return false, &deadline
	}
	rx.e.cancelDelivery(context.WithoutCancel(ctx), rx.run.ID, st.ID, d.ID, "the workflow step timed out after "+st.Timeout)
	return rx.botAttemptFailed(ctx, st, fmt.Sprintf("timed out after %s; delivery %s cancelled", st.Timeout, d.ID)), nil
}

// botAttemptFailed posts the message again, as a new delivery, while the
// step has retries left; otherwise it fails the step.
func (rx *runExec) botAttemptFailed(ctx context.Context, st *workflow.StepSpec, msg string) bool {
	row := rx.rows[st.ID]
	rx.callLog(ctx, row, "error: "+msg)
	if row.Attempt < st.Retry+1 {
		rx.e.log.Warn("bot attempt failed, retrying", "run", rx.run.ID, "step", st.ID, "attempt", row.Attempt, "err", msg)
		prev := row.Attempt
		rx.startBot(ctx, st, prev+1)
		if row.Status == store.StepWaiting {
			row.Error = fmt.Sprintf("attempt %d failed: %s; retrying", prev, msg)
			rx.persist(ctx, row)
		}
		return true
	}
	rx.finishStep(ctx, row, store.StepFailed, nil, msg)
	return true
}

// stopBotStep cancels the delivery of a waiting bot step whose run was
// cancelled.
func (rx *runExec) stopBotStep(ctx context.Context, id string) {
	row := rx.rows[id]
	if row.Status == store.StepWaiting && row.BotDeliveryID != "" {
		rx.e.cancelDelivery(ctx, rx.run.ID, id, row.BotDeliveryID, "the workflow run was cancelled")
	}
}

// cancelDelivery asks the bot inbox to cancel a bot step's delivery.
func (e *Engine) cancelDelivery(ctx context.Context, runID, stepID, deliveryID, reason string) {
	if e.d.Bots == nil {
		return
	}
	if err := e.d.Bots.CancelStep(ctx, deliveryID, reason); err != nil {
		e.log.Warn("cancel bot delivery", "run", runID, "step", stepID, "delivery", deliveryID, "err", err)
	}
}

// botEnded reports whether a waiting bot step's delivery ended, or is
// gone, without the engine having seen it yet.
func (rx *runExec) botEnded(ctx context.Context, id string) bool {
	row := rx.rows[id]
	if row.BotDeliveryID == "" {
		return false
	}
	d, err := rx.e.d.Store.GetBotDelivery(ctx, row.BotDeliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	return err == nil && (d.Status == store.DeliveryCompleted || d.Status == store.DeliveryFailed ||
		d.Status == store.DeliveryInterrupted || d.Status == store.DeliveryCancelled)
}

// capText cuts s to at most n bytes, on a character boundary.
func capText(s string, n int64) string {
	if int64(len(s)) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
