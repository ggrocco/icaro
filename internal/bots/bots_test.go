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
	if _, err := off.Create(ctx, "", CreateRequest{Name: "ops", Profile: "claude"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "bots are off") || !strings.Contains(err.Error(), "bots.profiles") {
		t.Fatalf("with no listed profile, bots are off and the error names bots.profiles: %v", err)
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

// fakeSessions records what the manager asks of the session spine.
type fakeSessions struct {
	calls   []string
	err     error
	changed []string
}

func (f *fakeSessions) StopBot(_ context.Context, id string) error {
	f.calls = append(f.calls, "stop "+id)
	return f.err
}

func (f *fakeSessions) RemoveBot(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove "+id)
	return f.err
}

func (f *fakeSessions) ResetBotLogin(_ context.Context, id string) ([]string, error) {
	f.calls = append(f.calls, "reset "+id)
	return f.changed, f.err
}

// Archiving and a new profile stop the bot's container, pausing lets its
// turns finish, removing removes its files, and reset-login resets its
// layer.
func TestBotSessions(t *testing.T) {
	ctx := context.Background()
	m, _ := newManager(t, "claude", "codex")
	fs := &fakeSessions{}
	m.SetSessions(fs)
	b, err := m.Create(ctx, "me", CreateRequest{Name: "ops", Profile: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(ctx, "ops", UpdateRequest{Instructions: ptr("new"), Profile: ptr("claude")}); err != nil || len(fs.calls) != 0 {
		t.Fatalf("instructions apply at the next start: %v %v", fs.calls, err)
	}
	if _, err := m.Update(ctx, "ops", UpdateRequest{Profile: ptr("codex")}); err != nil || strings.Join(fs.calls, ",") != "stop "+b.ID {
		t.Fatalf("a new profile stops the container: %v %v", fs.calls, err)
	}
	if _, err := m.Pause(ctx, "ops"); err != nil || len(fs.calls) != 1 {
		t.Fatalf("pausing lets running turns finish: %v %v", fs.calls, err)
	}
	fs.changed = []string{".claude/.credentials.json"}
	if got, err := m.ResetLogin(ctx, "ops"); err != nil || len(got.Changed) != 1 || fs.calls[1] != "reset "+b.ID {
		t.Fatalf("%v %v %v", got, fs.calls, err)
	}
	fs.changed = nil
	if got, err := m.ResetLogin(ctx, "ops"); err != nil || got.Changed == nil || len(got.Changed) != 0 {
		t.Fatalf("nothing changed is an empty list: %v %v", got, err)
	}
	if _, err := m.Archive(ctx, "ops"); err != nil || fs.calls[3] != "stop "+b.ID {
		t.Fatalf("archiving stops the container: %v %v", fs.calls, err)
	}
	if _, err := m.ResetLogin(ctx, "ops"); !errors.Is(err, ErrConflict) {
		t.Fatalf("an archived bot is read-only: %v", err)
	}
	if _, err := m.ResetLogin(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// The spine fails: the bot stays, so the call can be tried again.
	fs.err = errors.New("docker is down")
	if err := m.Remove(ctx, "ops"); err == nil || !strings.Contains(err.Error(), "docker is down") {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, "ops"); err != nil {
		t.Fatal("a failed removal keeps the bot", err)
	}
	if _, err := m.Archive(ctx, "ops"); err == nil {
		t.Fatal("archive with a container that cannot stop")
	}
	c, _ := m.Create(ctx, "me", CreateRequest{Name: "web", Profile: "claude"})
	if _, err := m.Update(ctx, c.Name, UpdateRequest{Profile: ptr("codex")}); err == nil {
		t.Fatal("a profile move with a container that cannot stop")
	}
	if _, err := m.ResetLogin(ctx, c.Name); err == nil {
		t.Fatal("reset-login that fails")
	}
	fs.err = nil
	if err := m.Remove(ctx, "ops"); err != nil || fs.calls[len(fs.calls)-1] != "remove "+b.ID {
		t.Fatalf("%v %v", fs.calls, err)
	}
	if _, err := m.Get(ctx, "ops"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// Without the spine, there is nothing to stop or reset.
	bare, _ := newManager(t, "claude")
	if _, err := bare.Create(ctx, "me", CreateRequest{Name: "x", Profile: "claude"}); err != nil {
		t.Fatal(err)
	}
	if got, err := bare.ResetLogin(ctx, "x"); err != nil || len(got.Changed) != 0 {
		t.Fatal(got, err)
	}
	if _, err := bare.Archive(ctx, "x"); err != nil {
		t.Fatal(err)
	}
}

// recComputers records what the manager asks of computers.
type recComputers struct {
	calls []string
	err   error
}

func (r *recComputers) StopBot(_ context.Context, id string) error {
	r.calls = append(r.calls, "stop "+id)
	return r.err
}

func (r *recComputers) ResetBot(_ context.Context, id string) error {
	r.calls = append(r.calls, "reset "+id)
	return r.err
}

// TestBotComputer checks a bot's computer field (ADR 0053): it names a
// listed computer profile, and the computer stops when the bot pauses,
// archives, is removed or moves to another computer profile.
func TestBotComputer(t *testing.T) {
	ctx := context.Background()
	m, _ := newManager(t, "claude")
	if _, err := m.Create(ctx, "", CreateRequest{Name: "early", Profile: "claude", Computer: "web"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "no computer profiles are configured") {
		t.Fatalf("no computer profiles: %v", err)
	}
	rec := &recComputers{}
	m.SetComputers(rec, []string{"web", "portal"})
	if got := m.ComputerProfiles(); strings.Join(got, ",") != "portal,web" {
		t.Fatalf("computer profiles %v", got)
	}
	if _, err := m.Create(ctx, "", CreateRequest{Name: "ops", Profile: "claude", Computer: "lan"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), `"lan" is not in computers.profiles (portal, web)`) {
		t.Fatalf("unlisted computer profile: %v", err)
	}
	b, err := m.Create(ctx, "", CreateRequest{Name: "scout", Profile: "claude", Computer: "web"})
	if err != nil || b.Computer != "web" {
		t.Fatalf("create %+v %v", b, err)
	}
	if err := m.ResetComputer(ctx, "scout"); err != nil {
		t.Fatal(err)
	}
	// An unchanged computer keeps running; a new one is a new boundary.
	same := "web"
	if _, err := m.Update(ctx, "scout", UpdateRequest{Computer: &same}); err != nil {
		t.Fatal(err)
	}
	portal := "portal"
	if b, err = m.Update(ctx, "scout", UpdateRequest{Computer: &portal}); err != nil || b.Computer != "portal" {
		t.Fatalf("update %+v %v", b, err)
	}
	if _, err := m.Pause(ctx, "scout"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Archive(ctx, "scout"); err != nil {
		t.Fatal(err)
	}
	if err := m.ResetComputer(ctx, "scout"); !errors.Is(err, ErrConflict) {
		t.Fatalf("reset an archived bot: %v", err)
	}
	if err := m.Remove(ctx, "scout"); err != nil {
		t.Fatal(err)
	}
	id := b.ID
	want := []string{"reset " + id, "stop " + id, "stop " + id, "stop " + id, "stop " + id}
	if strings.Join(rec.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v, want %v", rec.calls, want)
	}

	// Removing the computer leaves a bot without one.
	plain, err := m.Create(ctx, "", CreateRequest{Name: "plain", Profile: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ResetComputer(ctx, "plain"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "has no computer") {
		t.Fatalf("reset without a computer: %v", err)
	}
	if err := m.ResetComputer(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reset a missing bot: %v", err)
	}

	// A computer that cannot stop fails the change, which can be retried.
	rec.err = errors.New("docker down")
	if _, err := m.Create(ctx, "", CreateRequest{Name: "busy", Profile: "claude", Computer: "web"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(ctx, "", CreateRequest{Name: "wiped", Profile: "claude", Computer: "web"}); err != nil {
		t.Fatal(err)
	}
	none := ""
	for _, c := range []struct {
		name string
		op   func() error
	}{
		{"update", func() error { _, err := m.Update(ctx, "busy", UpdateRequest{Computer: &none}); return err }},
		{"reset", func() error { return m.ResetComputer(ctx, "wiped") }},
		{"pause", func() error { _, err := m.Pause(ctx, "plain"); return err }},
		{"archive", func() error { _, err := m.Archive(ctx, "plain"); return err }},
		{"remove", func() error { return m.Remove(ctx, "busy") }},
	} {
		if err := c.op(); err == nil || !strings.Contains(err.Error(), "docker down") {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	if _, err := m.Get(ctx, plain.ID); err != nil {
		t.Fatal(err)
	}

	// Without computers attached, a bot with a computer profile still
	// resets to nothing.
	m2, _ := newManager(t, "claude")
	m2.computerProfiles = []string{"web"}
	if _, err := m2.Create(ctx, "", CreateRequest{Name: "solo", Profile: "claude", Computer: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := m2.ResetComputer(ctx, "solo"); err != nil {
		t.Fatal(err)
	}
}
