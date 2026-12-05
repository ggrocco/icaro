package bots

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/store"
)

func newManager(t *testing.T, profiles ...string) (*Manager, *store.Store) {
	t.Helper()
	db, err := store.Open(context.Background(), store.SQLite, filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return New(db, profiles), db
}

func ptr(s string) *string { return &s }

func TestCreateAndRules(t *testing.T) {
	ctx := context.Background()
	m, _ := newManager(t, "claude", "codex")
	b, err := m.Create(ctx, "ui:me", CreateRequest{Name: "billing", DisplayName: "  Billing  ", Description: "Invoices", Profile: "claude", Instructions: "Be brief.\nNo emojis."})
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != StatusActive || b.DisplayName != "Billing" || b.CreatedBy != "ui:me" || !strings.HasPrefix(b.ID, "b_") {
		t.Fatalf("%+v", b)
	}
	if got := m.Profiles(); len(got) != 2 || got[0] != "claude" {
		t.Fatalf("profiles: %v", got)
	}

	for _, c := range []struct {
		req  CreateRequest
		want error
		msg  string
	}{
		{CreateRequest{Name: "billing", Profile: "claude"}, ErrConflict, "already exists"},
		{CreateRequest{Name: "Billing", Profile: "claude"}, ErrInvalid, "lowercase"},
		{CreateRequest{Name: "1bot", Profile: "claude"}, ErrInvalid, "start with a letter"},
		{CreateRequest{Name: "a" + strings.Repeat("b", 63), Profile: "claude"}, ErrInvalid, "63"},
		{CreateRequest{Name: "ops", Profile: "shell"}, ErrInvalid, `"shell" is not in bots.profiles (claude, codex)`},
		{CreateRequest{Name: "ops", Profile: "claude", DisplayName: strings.Repeat("x", MaxDisplayName+1)}, ErrInvalid, "display name"},
		{CreateRequest{Name: "ops", Profile: "claude", DisplayName: "two\nlines"}, ErrInvalid, "display name"},
		{CreateRequest{Name: "ops", Profile: "claude", Description: "bell\a"}, ErrInvalid, "description"},
		{CreateRequest{Name: "ops", Profile: "claude", Description: string([]byte{0xff})}, ErrInvalid, "description"},
		{CreateRequest{Name: "ops", Profile: "claude", Instructions: strings.Repeat("x", MaxInstructions+1)}, ErrInvalid, "instructions"},
		{CreateRequest{Name: "ops", Profile: "claude", Instructions: string([]byte{0xff})}, ErrInvalid, "instructions"},
	} {
		if _, err := m.Create(ctx, "", c.req); !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%+v: want %v containing %q, got %v", c.req, c.want, c.msg, err)
		}
	}

	off, _ := newManager(t)
	if _, err := off.Create(ctx, "", CreateRequest{Name: "ops", Profile: "claude"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "bots are off") {
		t.Fatalf("with no listed profile, bots are off: %v", err)
	}
}

func TestGetListUpdate(t *testing.T) {
	ctx := context.Background()
	m, _ := newManager(t, "claude", "codex")
	b, _ := m.Create(ctx, "", CreateRequest{Name: "billing", Profile: "claude"})
	if _, err := m.Create(ctx, "", CreateRequest{Name: "support", Profile: "codex"}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"billing", b.ID} {
		if got, err := m.Get(ctx, ref); err != nil || got.ID != b.ID {
			t.Fatalf("get %s: %+v %v", ref, got, err)
		}
	}
	if _, err := m.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	got, err := m.Update(ctx, "billing", UpdateRequest{DisplayName: ptr(" Billing "), Description: ptr("Vendor invoices"), Profile: ptr("codex"), Instructions: ptr("Check twice.")})
	if err != nil || got.DisplayName != "Billing" || got.Profile != "codex" || got.Instructions != "Check twice." || got.Description != "Vendor invoices" {
		t.Fatalf("update: %+v %v", got, err)
	}
	// Nil fields stay as they are.
	if got, _ := m.Update(ctx, "billing", UpdateRequest{}); got.Profile != "codex" || got.Instructions != "Check twice." {
		t.Fatalf("partial update: %+v", got)
	}
	if _, err := m.Update(ctx, "billing", UpdateRequest{Profile: ptr("shell")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unlisted profile is refused on update too: %v", err)
	}
	if _, err := m.Update(ctx, "nope", UpdateRequest{}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	if _, err := m.Archive(ctx, "support"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(ctx, "support", UpdateRequest{Description: ptr("x")}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("archived bots are read-only: %v", err)
	}
	live, _ := m.List(ctx, false)
	all, err := m.List(ctx, true)
	if err != nil || len(live) != 1 || live[0].Name != "billing" || len(all) != 2 {
		t.Fatalf("list: %+v %+v %v", live, all, err)
	}
}

func TestStatusMoves(t *testing.T) {
	ctx := context.Background()
	m, _ := newManager(t, "claude")
	if _, err := m.Create(ctx, "", CreateRequest{Name: "billing", Profile: "claude"}); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		op   func(context.Context, string) (*Bot, error)
		want string
		err  error
	}{
		{m.Resume, StatusActive, nil}, // already active: a no-op
		{m.Pause, StatusPaused, nil},
		{m.Pause, StatusPaused, nil}, // already paused: a no-op
		{m.Resume, StatusActive, nil},
		{m.Archive, StatusArchived, nil},
		{m.Archive, StatusArchived, nil},
		{m.Resume, "", ErrConflict}, // archived is final
		{m.Pause, "", ErrConflict},
	}
	for i, s := range steps {
		b, err := s.op(ctx, "billing")
		if s.err != nil {
			if !errors.Is(err, s.err) || !strings.Contains(err.Error(), "archived and cannot become") {
				t.Fatalf("step %d: want %v, got %v", i, s.err, err)
			}
			continue
		}
		if err != nil || b.Status != s.want {
			t.Fatalf("step %d: %+v %v", i, b, err)
		}
	}
	if _, err := m.Pause(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "billing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// raceStore lets the store report what a concurrent writer would cause.
type raceStore struct {
	*store.Store
	listErr, getErr, updateErr, statusErr, deleteErr error
}

func (r *raceStore) ListBots(ctx context.Context, all bool) ([]*store.BotRow, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.Store.ListBots(ctx, all)
}

func (r *raceStore) GetBot(ctx context.Context, ref string) (*store.BotRow, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	return r.Store.GetBot(ctx, ref)
}

func (r *raceStore) UpdateBot(ctx context.Context, b *store.BotRow) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	return r.Store.UpdateBot(ctx, b)
}

func (r *raceStore) SetBotStatus(ctx context.Context, id, status string, from ...string) error {
	if r.statusErr != nil {
		return r.statusErr
	}
	return r.Store.SetBotStatus(ctx, id, status, from...)
}

func (r *raceStore) DeleteBot(ctx context.Context, id string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	return r.Store.DeleteBot(ctx, id)
}

func TestStoreRacesAndFailures(t *testing.T) {
	ctx := context.Background()
	_, db := newManager(t)
	rs := &raceStore{Store: db}
	m := New(rs, []string{"claude"})
	if _, err := m.Create(ctx, "", CreateRequest{Name: "billing", Profile: "claude"}); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("disk on fire")

	// A status that changed between the read and the compare-and-set.
	rs.statusErr = store.ErrConflict
	if _, err := m.Pause(ctx, "billing"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "changed status meanwhile") {
		t.Fatalf("lost race: %v", err)
	}
	rs.statusErr = store.ErrNotFound
	if _, err := m.Pause(ctx, "billing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed meanwhile: %v", err)
	}
	rs.statusErr = nil

	// Archived between the read and the update.
	rs.updateErr = store.ErrConflict
	if _, err := m.Update(ctx, "billing", UpdateRequest{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("archived meanwhile: %v", err)
	}
	rs.updateErr = boom
	if _, err := m.Update(ctx, "billing", UpdateRequest{}); !errors.Is(err, boom) {
		t.Fatalf("store errors pass through: %v", err)
	}
	rs.updateErr = nil

	rs.deleteErr = store.ErrNotFound
	if err := m.Remove(ctx, "billing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed meanwhile: %v", err)
	}
	rs.deleteErr = nil

	rs.listErr = boom
	if _, err := m.List(ctx, true); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	rs.getErr = boom
	if _, err := m.Get(ctx, "billing"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := m.Update(ctx, "billing", UpdateRequest{}); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "billing"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := m.Archive(ctx, "billing"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := New(rs, []string{"claude"}).Create(ctx, "", CreateRequest{Name: "x", Profile: "claude"}); err != nil {
		t.Fatal(err) // create reads nothing
	}
	rs.getErr = nil

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(ctx, "", CreateRequest{Name: "late", Profile: "claude"}); err == nil || errors.Is(err, ErrConflict) {
		t.Fatalf("a closed store fails the create: %v", err)
	}
}
