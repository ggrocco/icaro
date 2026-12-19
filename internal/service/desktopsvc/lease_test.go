package desktopsvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/bots"
	"icaro/internal/computer"
	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/store"
)

type fakeBots map[string]*bots.Bot

func (f fakeBots) Get(_ context.Context, ref string) (*bots.Bot, error) {
	if ref == "boom" {
		return nil, errors.New("db down")
	}
	b, ok := f[ref]
	if !ok {
		return nil, bots.ErrNotFound
	}
	return b, nil
}

// fakeComputers keeps computer rows in the store and relays the screen
// to a channel.
type fakeComputers struct {
	st        *store.Store
	ensureErr error
	got       chan string
	sessions  map[string]bool // the sessions that have a computer
}

func (f *fakeComputers) HasComputer(_ context.Context, o computer.Owner) bool {
	return o.Kind == store.ComputerOwnerSession && f.sessions[o.ID]
}

func (f *fakeComputers) Get(ctx context.Context, o computer.Owner) (*computer.Computer, error) {
	row, err := f.st.GetComputerByOwner(ctx, o.Kind, o.ID)
	if errors.Is(err, store.ErrNotFound) {
		return &computer.Computer{OwnerKind: o.Kind, OwnerID: o.ID}, nil
	}
	if err != nil {
		return nil, err
	}
	return &computer.Computer{ID: row.ID, OwnerKind: o.Kind, OwnerID: o.ID}, nil
}

func (f *fakeComputers) Ensure(ctx context.Context, o computer.Owner) (*computer.Computer, error) {
	if f.ensureErr != nil {
		return nil, f.ensureErr
	}
	if _, err := f.st.EnsureComputer(ctx, o.Kind, o.ID, "web"); err != nil {
		return nil, err
	}
	return f.Get(ctx, o)
}

func (f *fakeComputers) Desktop(_ context.Context, _ computer.Owner, in io.Reader, out io.Writer) error {
	if _, err := out.Write([]byte("RFB 003.008\n")); err != nil {
		return err
	}
	relay(in, f.got)
	return nil
}

// relay sends what in carries to got, chunk by chunk, until it ends.
func relay(in io.Reader, got chan string) {
	buf := make([]byte, 256)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			got <- string(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// relayed waits until the chunks on got add up to want.
func relayed(t *testing.T, got chan string, want string) {
	t.Helper()
	var b strings.Builder
	for b.Len() < len(want) {
		select {
		case s := <-got:
			b.WriteString(s)
		case <-time.After(5 * time.Second):
			t.Fatalf("relayed %q, want %q", b.String(), want)
		}
	}
	if b.String() != want {
		t.Fatalf("relayed %q, want %q", b.String(), want)
	}
}

type leaseFixture struct {
	s     *Service
	st    *store.Store
	v     *computer.Viewers
	audit *rows
	comp  *fakeComputers
	scout *bots.Bot
}

func newLeaseFixture(t *testing.T) *leaseFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	row := &store.BotRow{Name: "scout", Profile: "claude", Computer: "web"}
	if err := st.CreateBot(ctx, row); err != nil {
		t.Fatal(err)
	}
	f := &leaseFixture{st: st, audit: &rows{}, comp: &fakeComputers{st: st, got: make(chan string, 64), sessions: map[string]bool{"s1": true, "c1": true, "cboom": true}}}
	f.scout = &bots.Bot{ID: row.ID, Name: "scout", Profile: "claude", Computer: "web", Status: bots.StatusActive}
	f.s = New(fakeSessions{}, f.audit)
	f.v = computer.NewViewers(computer.ViewerOptions{Store: st, Audit: f.s.AuditLease, Tick: time.Hour})
	f.s.SetLeases(f.v)
	f.s.SetComputers(fakeBots{
		"scout": f.scout,
		"plain": {ID: "b_plain", Name: "plain", Profile: "claude"},
		"old":   {ID: "b_old", Name: "old", Profile: "claude", Computer: "web", Status: bots.StatusArchived},
	}, f.comp)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = f.v.Run(runCtx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for {
		if _, err := f.v.Holder(ctx, computer.ComputerScreen(&computer.Computer{ID: "x"})); err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	return f
}

const (
	hello   = "RFB 003.008\n\x01\x00"
	key     = "\x04\x01\x00\x00\x00\x00\x00\x41"
	refresh = "\x03\x00\x00\x00\x00\x00\x00\x0a\x00\x0a"
	viewerA = "viewer-aaaaaaaaaaaa"
	viewerB = "viewer-bbbbbbbbbbbb"
)

// streamed runs v's stream over a pipe and returns the writer the viewer
// types into, and a channel with the stream's end.
func streamed(v *View) (*io.PipeWriter, chan error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := v.Stream(context.Background(), pr, io.Discard)
		_ = pr.Close()
		done <- err
	}()
	return pw, done
}

func TestSessionLease(t *testing.T) {
	ctx := context.Background()
	f := newLeaseFixture(t)

	// The input passes the filter: view-only drops keys.
	v, err := f.s.Open(ctx, "alice", "s1", viewerA)
	if err != nil {
		t.Fatal(err)
	}
	in, done := streamed(v)
	if _, err := io.WriteString(in, hello+key+refresh); err != nil {
		t.Fatal(err)
	}
	relayed(t, f.comp.got, "RFB 003.008\n\x01\x01"+refresh)
	c, _ := f.comp.Get(ctx, computer.Session("s1"))
	// Only the viewer connection that took the lease types.
	if _, err := f.s.TakeSession(ctx, "alice", "s1", ""); !isBadRequest(err) {
		t.Fatalf("no viewer: %v", err)
	}
	if _, err := f.s.TakeSession(ctx, "bob", "s1", viewerA); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("someone else's viewer: %v", err)
	}
	got, err := f.s.TakeSession(ctx, "alice", "s1", viewerA)
	if err != nil || got.Actor != "alice" || got.Status != computer.TakeoverActive {
		t.Fatalf("take %+v %v", got, err)
	}
	if _, err := io.WriteString(in, key); err != nil {
		t.Fatal(err)
	}
	relayed(t, f.comp.got, key)
	ret, err := f.s.ReleaseSession(ctx, "alice", "s1")
	if err != nil || ret.Outcome != computer.TakeoverReturned {
		t.Fatalf("release %+v %v", ret, err)
	}
	if _, err := io.WriteString(in, key+refresh); err != nil {
		t.Fatal(err)
	}
	relayed(t, f.comp.got, refresh)
	_ = in.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ReleaseSession(ctx, "alice", "s1"); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("release twice: %v", err)
	}
	v.Close(ctx, nil)
	if _, err := f.s.TakeSession(ctx, "alice", "s1", viewerA); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("a closed viewer: %v", err)
	}
	want := []string{
		"alice s1 browser desktop_open ok computer " + c.ID,
		"alice s1  desktop_control ok computer " + c.ID,
		"alice s1  desktop_control_end ok computer " + c.ID + ", returned: returned by alice",
		"alice s1 browser desktop_close ok computer " + c.ID + ", open 0s",
	}
	if len(f.audit.got) != len(want) {
		t.Fatalf("%q", f.audit.got)
	}
	for i, w := range want {
		if f.audit.got[i] != w {
			t.Fatalf("row %d: %q, want %q", i, f.audit.got[i], w)
		}
	}

	// Input the filter refuses ends the view.
	v, err = f.s.Open(ctx, "alice", "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	in, done = streamed(v)
	_, _ = io.WriteString(in, hello+"\x06")
	if err := <-done; !errors.Is(err, ErrRefused) {
		t.Fatalf("refused input: %v", err)
	}
	relayed(t, f.comp.got, "RFB 003.008\n\x01\x01")

	// Refusals.
	if _, err := f.s.Open(ctx, "alice", "s1", "short"); !isBadRequest(err) {
		t.Fatalf("bad viewer: %v", err)
	}
	if _, err := f.s.Open(ctx, "alice", "s1", viewerB); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Open(ctx, "alice", "s1", viewerB); !isBadRequest(err) {
		t.Fatalf("a viewer id twice: %v", err)
	}
	if !strings.HasSuffix(f.audit.got[len(f.audit.got)-1], "desktop_close error computer "+c.ID+", open 0s: invalid viewer: viewer "+viewerB+" is already open") {
		t.Fatalf("the refused open is closed: %q", f.audit.got[len(f.audit.got)-1])
	}
	if _, err := f.s.TakeSession(ctx, "alice", "nope", viewerA); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("no session: %v", err)
	}
	// Without the hub, a desktop is view-only and cannot be taken.
	bare := New(fakeSessions{}, f.audit)
	bare.SetComputers(fakeBots{}, f.comp)
	if v, err := bare.Open(ctx, "alice", "s1", viewerA); err != nil || v.viewer != nil {
		t.Fatalf("no hub: %+v %v", v, err)
	}
	var un *service.Unavailable
	if _, err := bare.TakeSession(ctx, "alice", "s1", viewerA); !errors.As(err, &un) {
		t.Fatalf("no hub: %v", err)
	}
	if _, err := bare.ReleaseSession(ctx, "alice", "s1"); !errors.As(err, &un) {
		t.Fatalf("no hub: %v", err)
	}
}

func TestBotLease(t *testing.T) {
	ctx := context.Background()
	f := newLeaseFixture(t)

	// A computer that never ran has nothing to take.
	if got, err := f.s.BotTakeover(ctx, "scout"); err != nil || got != nil {
		t.Fatalf("never ran: %+v %v", got, err)
	}
	if _, err := f.s.TakeBot(ctx, "alice", "scout", viewerA); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("never ran: %v", err)
	}
	// Opening the desktop starts the computer.
	v, err := f.s.OpenBot(ctx, "alice", "scout", viewerA)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := f.comp.Get(ctx, computer.Bot(f.scout.ID))
	if got, err := f.s.BotTakeover(ctx, "scout"); err != nil || got != nil {
		t.Fatalf("nothing asked: %+v %v", got, err)
	}
	if err := f.st.RequestTakeover(ctx, &store.TakeoverRow{ComputerID: c.ID, RequestedBy: f.scout.ID, Tab: "t_1", Message: "Solve it"}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.BotTakeover(ctx, "scout"); err != nil || got.Status != computer.TakeoverRequested || got.Message != "Solve it" {
		t.Fatalf("requested: %+v %v", got, err)
	}
	in, done := streamed(v)
	if _, err := io.WriteString(in, hello); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.TakeBot(ctx, "alice", "scout", ""); !isBadRequest(err) {
		t.Fatalf("no viewer: %v", err)
	}
	got, err := f.s.TakeBot(ctx, "alice", "scout", viewerA)
	if err != nil || got.Status != computer.TakeoverActive || got.Actor != "alice" {
		t.Fatalf("take %+v %v", got, err)
	}
	if _, err := io.WriteString(in, key); err != nil {
		t.Fatal(err)
	}
	relayed(t, f.comp.got, "RFB 003.008\n\x01\x01"+key)
	if got, err := f.s.ReturnBot(ctx, "alice", "scout"); err != nil || got.Outcome != computer.TakeoverReturned {
		t.Fatalf("return %+v %v", got, err)
	}
	if _, err := f.s.ReturnBot(ctx, "alice", "scout"); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("return twice: %v", err)
	}
	if _, err := f.s.TakeBot(ctx, "alice", "scout", viewerA); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.CancelBot(ctx, "alice", "scout"); err != nil || got.Outcome != computer.TakeoverCancelled {
		t.Fatalf("cancel %+v %v", got, err)
	}
	_ = in.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	v.Close(ctx, nil)
	what := "bot scout's computer " + c.ID
	for i, w := range []string{
		"alice  claude desktop_open ok " + what,
		"alice   desktop_control ok bot " + f.scout.ID + "'s computer " + c.ID,
		"alice   desktop_control_end ok bot " + f.scout.ID + "'s computer " + c.ID + ", returned: returned by alice",
	} {
		if f.audit.got[i] != w {
			t.Fatalf("row %d: %q, want %q", i, f.audit.got[i], w)
		}
	}
	if last := f.audit.got[len(f.audit.got)-1]; !strings.HasPrefix(last, "alice  claude desktop_close ok "+what+", open ") {
		t.Fatalf("close %q", last)
	}

	// Refusals.
	var un *service.Unavailable
	for ref, check := range map[string]func(error) bool{
		"nobody": func(err error) bool { return errors.Is(err, service.ErrNotFound) },
		"plain":  isBadRequest,
		"old":    func(err error) bool { return errors.Is(err, service.ErrConflict) },
		"boom":   func(err error) bool { return err != nil && err.Error() == "db down" },
	} {
		if _, err := f.s.OpenBot(ctx, "alice", ref, ""); !check(err) {
			t.Errorf("open %s: %v", ref, err)
		}
		if _, err := f.s.BotTakeover(ctx, ref); !check(err) {
			t.Errorf("takeover %s: %v", ref, err)
		}
		for name, op := range map[string]func(context.Context, string, string) (*Takeover, error){"return": f.s.ReturnBot, "cancel": f.s.CancelBot} {
			if _, err := op(ctx, "alice", ref); !check(err) {
				t.Errorf("%s %s: %v", name, ref, err)
			}
		}
	}
	if _, err := f.s.OpenBot(ctx, "alice", "scout", "short"); !isBadRequest(err) {
		t.Fatalf("bad viewer: %v", err)
	}
	f.comp.ensureErr = fmt.Errorf("%w: no free slot", computer.ErrNoSlot)
	if _, err := f.s.OpenBot(ctx, "alice", "scout", ""); !errors.As(err, &un) {
		t.Fatalf("no slot: %v", err)
	}
	if _, err := New(fakeSessions{}, f.audit).OpenBot(ctx, "alice", "scout", ""); !errors.As(err, &un) {
		t.Fatalf("no computers: %v", err)
	}
	noHub := New(fakeSessions{}, f.audit)
	noHub.SetComputers(fakeBots{"scout": f.scout}, f.comp)
	if _, err := noHub.BotTakeover(ctx, "scout"); !errors.As(err, &un) {
		t.Fatalf("no hub: %v", err)
	}
	_ = f.st.Close()
	if _, err := f.s.BotTakeover(ctx, "scout"); err == nil {
		t.Fatal("a closed store")
	}
}

func isBadRequest(err error) bool {
	var br *service.BadRequest
	return errors.As(err, &br)
}

func TestMapErr(t *testing.T) {
	for _, c := range []struct {
		in   error
		want func(error) bool
	}{
		{nil, func(err error) bool { return err == nil }},
		{session.ErrNotFound, func(err error) bool { return errors.Is(err, service.ErrNotFound) }},
		{computer.ErrNotFound, func(err error) bool { return errors.Is(err, service.ErrNotFound) }},
		{&session.ErrInvalid{Msg: "x"}, isBadRequest},
		{computer.ErrBadViewer, isBadRequest},
		{computer.ErrNoComputer, isBadRequest},
		{computer.ErrNoViewer, func(err error) bool {
			return errors.Is(err, service.ErrConflict) && strings.Contains(err.Error(), "open the desktop first")
		}},
		{computer.ErrLeaseHeld, func(err error) bool { return errors.Is(err, service.ErrConflict) }},
		{computer.ErrNoLease, func(err error) bool { return errors.Is(err, service.ErrConflict) }},
		{computer.ErrUnavailable, func(err error) bool { var u *service.Unavailable; return errors.As(err, &u) }},
		{io.EOF, func(err error) bool { return err == io.EOF }},
	} {
		if got := mapErr(c.in); !c.want(got) {
			t.Errorf("%v: %v", c.in, got)
		}
	}
	// A view-only connection never types.
	var vo viewOnly
	vo.Input()
	if vo.Controls() {
		t.Fatal("view-only controls")
	}
	var b bytes.Buffer
	if err := FilterRFB(&b, strings.NewReader(hello+key), vo); err != nil || b.String() != "RFB 003.008\n\x01\x01" {
		t.Fatalf("%q %v", b.String(), err)
	}
}

// A coding session whose profile names a computer profile shows its
// computer on its desktop, and its lease is the computer's (ADR 0053,
// settled question 2).
func TestSessionComputerLease(t *testing.T) {
	ctx := context.Background()
	f := newLeaseFixture(t)

	// Before the computer ran there is nothing to take.
	if _, err := f.s.TakeSession(ctx, "alice", "c1", viewerA); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("never ran: %v", err)
	}
	v, err := f.s.Open(ctx, "alice", "c1", viewerA)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := f.comp.Get(ctx, computer.Session("c1"))
	if c.ID == "" {
		t.Fatal("the desktop did not start the computer")
	}
	in, done := streamed(v)
	if _, err := io.WriteString(in, hello+key); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.TakeSession(ctx, "alice", "c1", viewerA)
	if err != nil || got.Status != computer.TakeoverActive || got.ID == "" {
		t.Fatalf("take %+v %v", got, err)
	}
	// The lease is the computer's: the agent's browser tools see it.
	if row, err := f.st.OpenTakeover(ctx, c.ID); err != nil || row.Status != store.TakeoverActive {
		t.Fatalf("lease %+v %v", row, err)
	}
	if _, err := io.WriteString(in, key); err != nil {
		t.Fatal(err)
	}
	relayed(t, f.comp.got, "RFB 003.008\n\x01\x01"+key)
	if got, err := f.s.ReleaseSession(ctx, "alice", "c1"); err != nil || got.Outcome != computer.TakeoverReturned {
		t.Fatalf("release %+v %v", got, err)
	}
	_ = in.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	v.Close(ctx, nil)
	want := []string{
		"alice c1 coder desktop_open ok computer " + c.ID,
		"alice c1  desktop_control ok computer " + c.ID,
		"alice c1  desktop_control_end ok computer " + c.ID + ", returned: returned by alice",
		"alice c1 coder desktop_close ok computer " + c.ID + ", open 0s",
	}
	if len(f.audit.got) != len(want) {
		t.Fatalf("%q", f.audit.got)
	}
	for i, w := range want {
		if f.audit.got[i] != w {
			t.Fatalf("row %d: %q, want %q", i, f.audit.got[i], w)
		}
	}

	// A session with neither a desktop nor a computer has no desktop.
	if _, err := f.s.Open(ctx, "alice", "plain", ""); !isBadRequest(err) {
		t.Fatalf("no desktop: %v", err)
	}
	if _, err := f.s.TakeSession(ctx, "alice", "plain", viewerA); !isBadRequest(err) {
		t.Fatalf("no desktop: %v", err)
	}
	// What cannot be read or started is said.
	if _, err := f.s.Open(ctx, "alice", "cboom", ""); err == nil || errors.Is(err, service.ErrNotFound) {
		t.Fatalf("unreadable session: %v", err)
	}
	f.comp.ensureErr = fmt.Errorf("%w: session c1 is stopped", computer.ErrUnavailable)
	var un *service.Unavailable
	if _, err := f.s.Open(ctx, "alice", "c1", ""); !errors.As(err, &un) {
		t.Fatalf("stopped: %v", err)
	}
	f.comp.ensureErr = nil
	f.comp.sessions["c2"] = true
	if _, err := f.st.EnsureComputer(ctx, store.ComputerOwnerSession, "c2", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ReleaseSession(ctx, "alice", "c2"); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("nothing to release: %v", err)
	}
}

// TestStreamReportsARefusalTheRelayEndedOn is a regression test: the
// filter used to close the relay's input before it handed Stream its
// error, so a relay that returned at once on that close let Stream poll
// for the error too early and report the refused view as a clean end.
func TestStreamReportsARefusalTheRelayEndedOn(t *testing.T) {
	for i := range 2000 {
		v := &View{stream: func(_ context.Context, in io.Reader, _ io.Writer) error {
			_, _ = io.Copy(io.Discard, in)
			return nil // the relay ends quietly when its input does
		}}
		if err := v.Stream(context.Background(), strings.NewReader(hello+"\x06"), io.Discard); !errors.Is(err, ErrRefused) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
}
