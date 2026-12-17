package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBots(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		defer func() { Now = time.Now }()
		Now = func() time.Time { return t0 }

		b := &BotRow{Name: "billing", DisplayName: "Billing", Description: "Invoices", Profile: "claude", Instructions: "Be brief.", CreatedBy: "local"}
		if err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(b.ID, "b_") || b.Status != BotActive || !b.CreatedAt.Equal(t0) {
			t.Fatalf("defaults: %+v", b)
		}
		if err := s.CreateBot(ctx, &BotRow{Name: "billing", Profile: "codex"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("a taken name is a conflict: %v", err)
		}
		if err := s.CreateBot(ctx, &BotRow{Name: "support", Profile: "codex", Status: BotPaused}); err != nil {
			t.Fatal(err)
		}

		for _, ref := range []string{b.ID, "billing"} {
			got, err := s.GetBot(ctx, ref)
			if err != nil || got.ID != b.ID || got.Instructions != "Be brief." || got.DisplayName != "Billing" || got.CreatedBy != "local" {
				t.Fatalf("get %s: %+v %v", ref, got, err)
			}
		}
		if _, err := s.GetBot(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}

		Now = func() time.Time { return t0.Add(time.Minute) }
		if b.Computer != "" {
			t.Fatalf("a bot has no computer unless one is named: %+v", b)
		}
		b.Description, b.Profile, b.Instructions, b.Computer = "Vendor invoices", "codex", "Be thorough.", "web"
		if err := s.UpdateBot(ctx, b); err != nil || !b.UpdatedAt.Equal(t0.Add(time.Minute)) {
			t.Fatal(err, b.UpdatedAt)
		}
		if got, _ := s.GetBot(ctx, "billing"); got.Profile != "codex" || got.Instructions != "Be thorough." || got.Computer != "web" || got.Name != "billing" {
			t.Fatalf("update: %+v", got)
		}
		if err := s.UpdateBot(ctx, &BotRow{ID: "b_missing"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("update missing: %v", err)
		}

		// Status moves are compare-and-set from the listed statuses.
		if err := s.SetBotStatus(ctx, b.ID, BotPaused, BotActive); err != nil {
			t.Fatal(err)
		}
		if err := s.SetBotStatus(ctx, b.ID, BotPaused, BotActive); !errors.Is(err, ErrConflict) {
			t.Fatalf("a stale move is a conflict: %v", err)
		}
		if err := s.SetBotStatus(ctx, "b_missing", BotPaused, BotActive); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing move: %v", err)
		}
		if err := s.SetBotStatus(ctx, b.ID, BotActive); err == nil {
			t.Fatal("a move needs a status to move from")
		}
		if err := s.SetBotStatus(ctx, b.ID, BotArchived, BotActive, BotPaused); err != nil {
			t.Fatal(err)
		}
		// An archived bot is read-only.
		if err := s.UpdateBot(ctx, b); !errors.Is(err, ErrConflict) {
			t.Fatalf("update archived: %v", err)
		}

		live, err := s.ListBots(ctx, false)
		if err != nil || len(live) != 1 || live[0].Name != "support" || live[0].Status != BotPaused {
			t.Fatalf("list hides archived: %+v %v", live, err)
		}
		all, err := s.ListBots(ctx, true)
		if err != nil || len(all) != 2 || all[0].Name != "billing" || all[1].Name != "support" {
			t.Fatalf("list all, by name: %+v %v", all, err)
		}

		// Deleting a bot deletes its computer and the computer's takeovers.
		c, err := s.EnsureComputer(ctx, ComputerOwnerBot, b.ID, "web")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RequestTakeover(ctx, &TakeoverRow{ComputerID: c.ID, RequestedBy: b.ID, DeliveryID: "d1"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteBot(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetComputer(ctx, c.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("the bot's computer outlived it: %v", err)
		}
		if tk, err := s.ListTakeovers(ctx, c.ID, 0); err != nil || len(tk) != 0 {
			t.Fatalf("the computer's takeovers outlived it: %+v %v", tk, err)
		}
		if err := s.DeleteBot(ctx, b.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("delete twice: %v", err)
		}
		// The name is free again.
		if err := s.CreateBot(ctx, &BotRow{Name: "billing", Profile: "claude"}); err != nil {
			t.Fatal(err)
		}
	})
}
