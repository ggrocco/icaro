package botsvc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"icaro/internal/bots"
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
	return New(bots.New(db, []string{"claude"})), db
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
