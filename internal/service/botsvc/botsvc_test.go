package botsvc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"icaro/internal/bots"
	"icaro/internal/computer"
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

// fakeComputers answers like computer.Manager.
type fakeComputers struct {
	get, stop error
	stopped   []string
	reset     []string
	// logRead is the last ReadLog's arguments.
	logRead []any
}

func (f *fakeComputers) Tabs(_ context.Context, o computer.Owner) ([]computer.Tab, error) {
	if f.get != nil {
		return nil, f.get
	}
	return []computer.Tab{{TabInfo: computer.TabInfo{Tab: "t1", State: "open"}, Thread: "th_" + o.ID}}, nil
}

func (f *fakeComputers) ReadLog(o computer.Owner, n int, thread string) ([]computer.LogLine, error) {
	f.logRead = []any{o.ID, n, thread}
	if f.get != nil {
		return nil, f.get
	}
	return []computer.LogLine{{Tool: computer.ToolBrowserOpen, Thread: thread, Outcome: "ok"}}, nil
}

func (f *fakeComputers) Get(_ context.Context, o computer.Owner) (*computer.Computer, error) {
	if f.get != nil {
		return nil, f.get
	}
	return &computer.Computer{OwnerKind: o.Kind, OwnerID: o.ID, Profile: "web", Status: store.ComputerStopped}, nil
}

func (f *fakeComputers) StopBot(_ context.Context, id string) error {
	f.stopped = append(f.stopped, id)
	return f.stop
}

func (f *fakeComputers) Stop(ctx context.Context, o computer.Owner) error {
	return f.StopBot(ctx, o.ID)
}

func (f *fakeComputers) ResetBot(_ context.Context, id string) error {
	f.reset = append(f.reset, id)
	return f.stop
}

func TestComputers(t *testing.T) {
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
	s := New(m, nil)
	if got := s.ComputerProfiles(); got == nil || len(got) != 0 {
		t.Fatalf("no computer profiles is an empty list: %v", got)
	}
	fc := &fakeComputers{}
	m.SetComputers(fc, []string{"web"})
	if got := s.ComputerProfiles(); len(got) != 1 || got[0] != "web" {
		t.Fatalf("computer profiles %v", got)
	}
	scout, err := s.Create(ctx, "", CreateRequest{Name: "scout", Profile: "claude", Computer: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "", CreateRequest{Name: "plain", Profile: "claude"}); err != nil {
		t.Fatal(err)
	}
	var br *service.BadRequest
	var un *service.Unavailable
	// A daemon without computers says so.
	if _, err := s.Computer(ctx, "scout"); !errors.As(err, &un) {
		t.Fatalf("no computers: %v", err)
	}
	s.SetComputers(fc)
	if c, err := s.Computer(ctx, "scout"); err != nil || c.OwnerID != scout.ID || c.Status != store.ComputerStopped {
		t.Fatalf("computer %+v %v", c, err)
	}
	if _, err := s.Computer(ctx, "plain"); !errors.As(err, &br) {
		t.Fatalf("a bot without a computer: %v", err)
	}
	if _, err := s.Computer(ctx, "nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("missing bot: %v", err)
	}
	if err := s.StopComputer(ctx, "scout"); err != nil || len(fc.stopped) != 1 {
		t.Fatalf("stop %v %v", fc.stopped, err)
	}
	if err := s.StopComputer(ctx, "plain"); !errors.As(err, &br) {
		t.Fatalf("stop without a computer: %v", err)
	}
	if err := s.ResetComputer(ctx, "scout"); err != nil || len(fc.reset) != 1 {
		t.Fatalf("reset %v %v", fc.reset, err)
	}
	if err := s.ResetComputer(ctx, "plain"); !errors.As(err, &br) {
		t.Fatalf("reset without a computer: %v", err)
	}
	if tabs, err := s.Tabs(ctx, "scout"); err != nil || len(tabs) != 1 || tabs[0].Thread != "th_"+scout.ID {
		t.Fatalf("tabs %+v %v", tabs, err)
	}
	if _, err := s.Tabs(ctx, "plain"); !errors.As(err, &br) {
		t.Fatalf("tabs without a computer: %v", err)
	}
	if lines, err := s.BrowserLog(ctx, "scout", LogQuery{}); err != nil || len(lines) != 1 || fc.logRead[1] != DefaultLogLines || fc.logRead[2] != "" {
		t.Fatalf("log %+v %v %v", lines, fc.logRead, err)
	}
	if _, err := s.BrowserLog(ctx, "scout", LogQuery{Limit: 7, Thread: "th_1"}); err != nil || fc.logRead[0] != scout.ID || fc.logRead[1] != 7 || fc.logRead[2] != "th_1" {
		t.Fatalf("log query %v %v", fc.logRead, err)
	}
	if _, err := s.BrowserLog(ctx, "scout", LogQuery{Limit: -1}); !errors.As(err, &br) {
		t.Fatalf("a negative limit: %v", err)
	}
	if _, err := s.BrowserLog(ctx, "plain", LogQuery{}); !errors.As(err, &br) {
		t.Fatalf("log without a computer: %v", err)
	}
	for _, c := range []struct {
		err  error
		want func(error) bool
	}{
		{computer.ErrNotFound, func(e error) bool { return errors.Is(e, service.ErrNotFound) }},
		{computer.ErrNoComputer, func(e error) bool { return errors.As(e, &br) }},
		{computer.ErrUnavailable, func(e error) bool { return errors.As(e, &un) }},
		{computer.ErrNoSlot, func(e error) bool { return errors.As(e, &un) }},
		{errors.New("docker down"), func(e error) bool { return e != nil && e.Error() == "docker down" }},
	} {
		fc.get = c.err
		if _, err := s.Computer(ctx, "scout"); !c.want(err) {
			t.Fatalf("%v mapped to %v", c.err, err)
		}
		if _, err := s.Tabs(ctx, "scout"); !c.want(err) {
			t.Fatalf("tabs: %v mapped to %v", c.err, err)
		}
		if _, err := s.BrowserLog(ctx, "scout", LogQuery{}); !c.want(err) {
			t.Fatalf("log: %v mapped to %v", c.err, err)
		}
	}
}
