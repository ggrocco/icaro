package bots

import (
	"context"
	"errors"
	"testing"

	"icaro/internal/store"
)

// lookupFails plays a bot that is gone, or a store that fails, between
// listing deliveries and naming their bots.
type lookupFails struct {
	*store.Store
	gone string
	err  error
}

func (l *lookupFails) GetBot(ctx context.Context, ref string) (*store.BotRow, error) {
	switch {
	case l.err != nil:
		return nil, l.err
	case ref != "" && ref == l.gone:
		return nil, store.ErrNotFound
	}
	return l.Store.GetBot(ctx, ref)
}

// A person watches every bot's deliveries at once: each comes with its
// bot's name and message, and the origin filter finds their own.
func TestAllDeliveries(t *testing.T) {
	ctx := context.Background()
	var l *lookupFails
	it := newInboxTest(t, func(o *InboxOptions) {
		l = &lookupFails{Store: o.Store.(*store.Store)}
		o.Store = l
	})
	billing := it.bot(t, "billing")
	it.bot(t, "support")
	first := it.send(t, "billing", "first")
	it.turn(t).end <- Outcome{Status: TurnFailed, Error: "the portal is down"}
	it.wait(t, "billing", first.Delivery.ID, DeliveryFailed)
	second := it.send(t, "support", "second")
	it.turn(t).end <- Outcome{Status: TurnCompleted, Reply: "done"}
	it.wait(t, "support", second.Delivery.ID, DeliveryCompleted)

	failed, err := it.in.AllDeliveries(ctx, DeliveryFilter{Statuses: []string{DeliveryFailed, DeliveryInterrupted}, Origins: []string{OriginPerson}})
	if err != nil || len(failed) != 1 || failed[0].ID != first.Delivery.ID || failed[0].Bot != "billing" ||
		failed[0].Error != "the portal is down" || failed[0].Message == nil || failed[0].Message.Body != "first" {
		t.Fatalf("a person's failed delivery: %+v %v", failed, err)
	}
	all, err := it.in.AllDeliveries(ctx, DeliveryFilter{Limit: MaxListed + 1})
	if err != nil || len(all) != 2 || all[0].Bot != "support" || all[1].Bot != "billing" {
		t.Fatalf("newest first: %+v %v", all, err)
	}
	if none, err := it.in.AllDeliveries(ctx, DeliveryFilter{Origins: []string{OriginWorkflow, OriginBot}}); err != nil || len(none) != 0 {
		t.Fatalf("no bot or workflow sent anything: %+v %v", none, err)
	}
	for _, f := range []DeliveryFilter{{Thread: ThreadMain}, {Statuses: []string{"done"}}, {Origins: []string{"robot"}}} {
		if _, err := it.in.AllDeliveries(ctx, f); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", f, err)
		}
	}

	// A bot deleted between the listing and its lookup is left out; a
	// store that fails fails the listing.
	l.gone = billing.ID
	if left, err := it.in.AllDeliveries(ctx, DeliveryFilter{}); err != nil || len(left) != 1 || left[0].Bot != "support" {
		t.Fatalf("a deleted bot's deliveries: %+v %v", left, err)
	}
	l.gone, l.err = "", errors.New("disk full")
	if _, err := it.in.AllDeliveries(ctx, DeliveryFilter{}); err == nil {
		t.Fatal("a failed bot lookup is an error")
	}
	l.err = nil
	for _, table := range []string{"bot_deliveries", "bot_messages"} {
		show := hide(t, it.db, table)
		if _, err := it.in.AllDeliveries(ctx, DeliveryFilter{}); err == nil {
			t.Errorf("without %s: no error", table)
		}
		show()
	}

	// With no limit, the listing stops at 50.
	it.bot(t, "queue")
	if _, err := it.m.Pause(ctx, "queue"); err != nil {
		t.Fatal(err)
	}
	for range 49 {
		it.send(t, "queue", "later")
	}
	if all, err := it.in.AllDeliveries(ctx, DeliveryFilter{}); err != nil || len(all) != 50 {
		t.Fatalf("default limit: %d %v", len(all), err)
	}
}
