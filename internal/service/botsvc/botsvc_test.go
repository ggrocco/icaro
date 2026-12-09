package botsvc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"icaro/internal/bots"
	"icaro/internal/config"
	"icaro/internal/service"
	"icaro/internal/store"
)

func newService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	m := bots.New(db, []string{"claude"})
	// The inbox is not run: messages stay queued.
	in := bots.NewInbox(bots.InboxOptions{Store: db, Config: &config.Config{}})
	m.SetInbox(in)
	return New(m, in), db
}

func TestBots(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t)

	b, err := s.Create(ctx, "", CreateRequest{Name: "billing", Profile: "claude"})
	if err != nil || b.CreatedBy != "unknown" {
		t.Fatalf("an anonymous caller is recorded as unknown: %+v %v", b, err)
	}
	if b, err := s.Create(ctx, "token:ci", CreateRequest{Name: "support", Profile: "claude"}); err != nil || b.CreatedBy != "token:ci" {
		t.Fatalf("%+v %v", b, err)
	}

	var br *service.BadRequest
	if _, err := s.Create(ctx, "", CreateRequest{Name: "Bad", Profile: "claude"}); !errors.As(err, &br) {
		t.Fatalf("an invalid bot is a bad request: %v", err)
	}
	var cf *service.Conflict
	if _, err := s.Create(ctx, "", CreateRequest{Name: "billing", Profile: "claude"}); !errors.As(err, &cf) {
		t.Fatalf("a taken name is a conflict: %v", err)
	}
	if _, err := s.Get(ctx, "nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a missing bot is not found: %v", err)
	}
	if got, err := s.Get(ctx, "billing"); err != nil || got.ID != b.ID {
		t.Fatalf("%+v %v", got, err)
	}
	desc := "Invoices"
	if got, err := s.Update(ctx, "billing", UpdateRequest{Description: &desc}); err != nil || got.Description != "Invoices" {
		t.Fatalf("%+v %v", got, err)
	}

	for _, m := range []struct{ action, want string }{
		{ActionPause, bots.StatusPaused}, {ActionResume, bots.StatusActive}, {ActionArchive, bots.StatusArchived},
	} {
		if got, err := s.Move(ctx, "support", m.action); err != nil || got.Status != m.want {
			t.Fatalf("%s: %+v %v", m.action, got, err)
		}
	}
	if _, err := s.Move(ctx, "support", ActionResume); !errors.As(err, &cf) {
		t.Fatalf("an archived bot cannot resume: %v", err)
	}
	if _, err := s.Move(ctx, "billing", "explode"); !errors.As(err, &br) {
		t.Fatalf("an unknown action is a bad request: %v", err)
	}
	if r, err := s.ResetLogin(ctx, "billing"); err != nil || r.Changed == nil {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.ResetLogin(ctx, "support"); !errors.As(err, &cf) {
		t.Fatalf("an archived bot is read-only: %v", err)
	}
	live, err := s.List(ctx, false)
	if err != nil || len(live) != 1 || live[0].Name != "billing" {
		t.Fatalf("%+v %v", live, err)
	}
	if all, _ := s.List(ctx, true); len(all) != 2 {
		t.Fatalf("%+v", all)
	}
	if err := s.Remove(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, "billing"); !errors.Is(err, service.ErrNotFound) {
		t.Fatal(err)
	}

	// Errors the service has no mapping for pass through unchanged.
	_ = db.Close()
	if _, err := s.List(ctx, true); err == nil || errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a store failure is not dressed up: %v", err)
	}
}

func TestInbox(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	if _, err := s.Create(ctx, "ana", CreateRequest{Name: "billing", Profile: "claude"}); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "billing", "", SendRequest{Text: "hello"})
	if err != nil || sent.Message.Actor != "unknown" || sent.Delivery.Status != bots.DeliveryQueued {
		t.Fatalf("send: %+v %v", sent, err)
	}
	var br *service.BadRequest
	if _, err := s.Send(ctx, "billing", "ana", SendRequest{}); !errors.As(err, &br) {
		t.Fatalf("empty message: %v", err)
	}
	task, err := s.Send(ctx, "billing", "ana", SendRequest{Text: "task", Thread: bots.NewThread})
	if err != nil {
		t.Fatal(err)
	}
	if threads, err := s.Threads(ctx, "billing", false); err != nil || len(threads) != 2 {
		t.Fatalf("threads: %+v %v", threads, err)
	}
	if th, err := s.Thread(ctx, "billing", sent.Thread.ID); err != nil || len(th.Messages) != 1 {
		t.Fatalf("thread: %+v %v", th, err)
	}
	if ds, err := s.Deliveries(ctx, "billing", DeliveryFilter{Statuses: []string{bots.DeliveryQueued}}); err != nil || len(ds) != 2 {
		t.Fatalf("deliveries: %+v %v", ds, err)
	}
	if ds, err := s.AllDeliveries(ctx, DeliveryFilter{Origins: []string{bots.OriginPerson}}); err != nil || len(ds) != 2 || ds[0].Bot != "billing" {
		t.Fatalf("every bot's deliveries: %+v %v", ds, err)
	}
	var bad *service.BadRequest
	if _, err := s.AllDeliveries(ctx, DeliveryFilter{Origins: []string{"robot"}}); !errors.As(err, &bad) {
		t.Fatalf("unknown origin: %v", err)
	}
	if d, err := s.Delivery(ctx, "billing", sent.Delivery.ID); err != nil || d.Message.Body != "hello" {
		t.Fatalf("delivery: %+v %v", d, err)
	}
	if d, err := s.Cancel(ctx, "billing", sent.Delivery.ID, ""); err != nil || d.Status != bots.DeliveryCancelled || d.Error != "cancelled by unknown" {
		t.Fatalf("cancel: %+v %v", d, err)
	}
	var conflict *service.Conflict
	if _, err := s.Cancel(ctx, "billing", sent.Delivery.ID, "ana"); !errors.As(err, &conflict) {
		t.Fatalf("cancel twice: %v", err)
	}
	if r, err := s.Retry(ctx, "billing", sent.Delivery.ID, "ana"); err != nil || r.Message.Body != "hello" {
		t.Fatalf("retry: %+v %v", r, err)
	}
	if th, err := s.CloseThread(ctx, "billing", task.Thread.ID, ""); err != nil || th.Status != bots.ThreadClosed {
		t.Fatalf("close: %+v %v", th, err)
	}
	if _, err := s.Thread(ctx, "nobody", "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("missing bot: %v", err)
	}

	// A daemon with no session runtime runs no bots.
	off := New(bots.New(nil, nil), nil)
	if p := s.Profiles(); len(p) != 1 || p[0] != "claude" {
		t.Fatalf("profiles: %v", p)
	}
	if p := off.Profiles(); p == nil || len(p) != 0 {
		t.Fatalf("no profiles: %#v", p)
	}
	var un *service.Unavailable
	for name, call := range map[string]func() error{
		"send":    func() error { _, err := off.Send(ctx, "b", "", SendRequest{}); return err },
		"threads": func() error { _, err := off.Threads(ctx, "b", false); return err },
		"thread":  func() error { _, err := off.Thread(ctx, "b", "t"); return err },
		"close":   func() error { _, err := off.CloseThread(ctx, "b", "t", ""); return err },
		"list":    func() error { _, err := off.Deliveries(ctx, "b", DeliveryFilter{}); return err },
		"all":     func() error { _, err := off.AllDeliveries(ctx, DeliveryFilter{}); return err },
		"get":     func() error { _, err := off.Delivery(ctx, "b", "d"); return err },
		"cancel":  func() error { _, err := off.Cancel(ctx, "b", "d", ""); return err },
		"retry":   func() error { _, err := off.Retry(ctx, "b", "d", ""); return err },
	} {
		if err := call(); !errors.As(err, &un) {
			t.Errorf("%s without an inbox: %v", name, err)
		}
	}
}
