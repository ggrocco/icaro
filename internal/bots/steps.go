package bots

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"icaro/internal/store"
	"icaro/internal/workflow"
)

// Bot steps (ADR 0052): a workflow's bot step posts a message with origin
// workflow:<run>/<step>, and its run waits, parked, for the delivery's
// end, which wakes it.

var _ workflow.BotSteps = (*Inbox)(nil)

// PostStep posts a bot step's message and returns its delivery's id. A
// bot that is paused, archived or missing refuses it. Without a thread
// key each post opens a new task thread, titled with the workflow and
// step; with one it continues the bot's open thread with the key
// <workflow>/<key>, or opens it. The store books the delivery on the
// step run in the same transaction, and a post repeated under the same
// idempotency key finds the delivery it made.
func (in *Inbox) PostStep(ctx context.Context, p workflow.BotStepPost) (string, error) {
	text := strings.TrimSpace(p.Message)
	switch {
	case text == "":
		return "", fmt.Errorf("%w: the message rendered empty", ErrInvalid)
	case len(text) > MaxMessage || !utf8.ValidString(text):
		return "", fmt.Errorf("%w: the message must be UTF-8 text of at most %d bytes; it rendered %d", ErrInvalid, MaxMessage, len(text))
	}
	bot, err := in.bot(ctx, p.Bot)
	if err != nil {
		return "", err
	}
	if bot.Status != store.BotActive {
		return "", fmt.Errorf("%w: bot %q is %s", ErrConflict, bot.Name, bot.Status)
	}
	ref := p.RunID + "/" + p.StepID
	th := &store.BotThread{BotID: bot.ID, Kind: ThreadTask, Title: clip(p.Workflow+" / "+p.StepID, MaxThreadTitle-1),
		OpenedByKind: OriginWorkflow, OpenedByRef: ref}
	if p.Thread != "" {
		th.Key, th.Title = p.Workflow+"/"+p.Thread, clip(p.Workflow+" / "+p.Thread, MaxThreadTitle-1)
	}
	m := &store.BotMessage{BotID: bot.ID, Role: store.BotMessageIn, Body: in.redact(ctx, text),
		OriginKind: OriginWorkflow, OriginRef: ref, Actor: "run:" + p.RunID}
	post := store.BotPost{Thread: th, Message: m, Delivery: &store.BotDelivery{}, IdempotencyKey: p.IdempotencyKey,
		Step: &store.BotStepBooking{RunID: p.RunID, StepID: p.StepID}}
	err = in.o.Store.PostBotMessage(ctx, post)
	if errors.Is(err, store.ErrConflict) {
		// Another run opened the keyed thread, or this post's key was
		// used, meanwhile: posting again finds them.
		*th = store.BotThread{BotID: th.BotID, Kind: th.Kind, Title: th.Title, Key: th.Key, OpenedByKind: th.OpenedByKind, OpenedByRef: th.OpenedByRef}
		err = in.o.Store.PostBotMessage(ctx, post)
	}
	if err != nil {
		return "", err
	}
	in.Poke(bot.ID)
	return post.Delivery.ID, nil
}

// CancelStep cancels a bot step's delivery with reason: a queued one, or
// one waiting for a person, at once, and a running one by stopping its
// turn, which records it cancelled. One that ended, or is gone with its bot, is left as it is.
func (in *Inbox) CancelStep(ctx context.Context, deliveryID, reason string) error {
	d, err := in.o.Store.GetBotDelivery(ctx, deliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// A handoff nobody answered expires with its step's deadline (ADR 0056).
	if _, err := in.cancel(ctx, d, reason, store.TakeoverExpired); err != nil && !errors.Is(err, ErrConflict) {
		return err
	}
	return nil
}
