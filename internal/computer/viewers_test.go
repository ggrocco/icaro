package computer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"icaro/internal/store"
)

// leaseLog records what the hub reports through its options.
type leaseLog struct {
	mu          sync.Mutex
	events      []LeaseEvent
	pokes       []string
	invalidated []string
}

func (l *leaseLog) audit(_ context.Context, e LeaseEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *leaseLog) poke(bot string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pokes = append(l.pokes, bot)
}

func (l *leaseLog) invalidate(_ context.Context, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.invalidated = append(l.invalidated, id)
	return nil
}

// take returns and clears what was recorded.
func (l *leaseLog) take() (events []LeaseEvent, pokes, invalidated []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	events, pokes, invalidated = l.events, l.pokes, l.invalidated
	l.events, l.pokes, l.invalidated = nil, nil, nil
	return events, pokes, invalidated
}

// venv is a viewers' hub over a manager env.
type venv struct {
	*env
	v   *Viewers
	log *leaseLog
}

func newViewersEnv(t *testing.T, timeout time.Duration) *venv {
	t.Helper()
	e := newEnv(t, 4)
	e.run()
	ve := &venv{env: e, log: &leaseLog{}}
	ve.v = ve.hub(timeout)
	ve.runHub(ve.v)
	return ve
}

func (ve *venv) hub(timeout time.Duration) *Viewers {
	return NewViewers(ViewerOptions{Store: ve.fs, Invalidate: ve.log.invalidate, Poke: ve.log.poke, Audit: ve.log.audit,
		Timeout: timeout, Tick: 2 * time.Millisecond, Now: ve.clk.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func (ve *venv) runHub(v *Viewers) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = v.Run(ctx); close(done) }()
	<-v.started
	ve.t.Cleanup(func() { cancel(); <-done })
	return func() { cancel(); <-done }
}

func (ve *venv) attach(s Screen, id, actor string) *Viewer {
	ve.t.Helper()
	w, err := ve.v.Attach(context.Background(), s, id, actor)
	if err != nil {
		ve.t.Fatalf("attach %s: %v", id, err)
	}
	return w
}

func (ve *venv) holder(s Screen) string {
	ve.t.Helper()
	id, err := ve.v.Holder(context.Background(), s)
	if err != nil {
		ve.t.Fatal(err)
	}
	return id
}

func (ve *venv) last(computerID string) *store.TakeoverRow {
	ve.t.Helper()
	rows, err := ve.st.ListTakeovers(context.Background(), computerID, 1)
	if err != nil || len(rows) == 0 {
		ve.t.Fatalf("takeovers: %v %v", rows, err)
	}
	return rows[0]
}

// ends returns the outcomes and reasons of the recorded lease ends.
func ends(events []LeaseEvent) []string {
	var out []string
	for _, e := range events {
		if !e.Started {
			out = append(out, e.Actor+" "+e.Outcome+": "+e.Reason)
		}
	}
	return out
}

const (
	anaView  = "viewer-ana-00000001"
	anaView2 = "viewer-ana-00000002"
	beaView  = "viewer-bea-00000001"
)

func TestViewersComputerLease(t *testing.T) {
	ve := newViewersEnv(t, time.Minute)
	ctx := context.Background()
	c, err := ve.m.Ensure(ctx, ve.bot("scout", "web"))
	if err != nil {
		t.Fatal(err)
	}
	s := ComputerScreen(c)
	if s.Key != c.ID || s.Computer != c.ID || s.Bot != c.OwnerID || s.Session != "" {
		t.Fatalf("screen %+v", s)
	}

	// Viewer ids are drawn by the client, once per connection.
	for _, id := range []string{"short", "has a space in it!!", "x" + string(make([]byte, 70))} {
		if _, err := ve.v.Attach(ctx, s, id, "ana"); !errors.Is(err, ErrBadViewer) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
	w1 := ve.attach(s, anaView, "ana")
	if _, err := ve.v.Attach(ctx, s, anaView, "ana"); !errors.Is(err, ErrBadViewer) {
		t.Fatalf("a viewer id twice: %v", err)
	}
	w2 := ve.attach(s, beaView, "bea")
	if _, err := ve.v.Current(ctx, s); !errors.Is(err, ErrNoLease) {
		t.Fatalf("current: %v", err)
	}

	// The lease is bound to the connection of the person who took it.
	if _, err := ve.v.Take(ctx, s, "viewer-none-0000001", "ana"); !errors.Is(err, ErrNoViewer) {
		t.Fatalf("unknown viewer: %v", err)
	}
	if _, err := ve.v.Take(ctx, s, anaView, "bea"); !errors.Is(err, ErrNoViewer) {
		t.Fatalf("someone else's viewer: %v", err)
	}
	got, err := ve.v.Take(ctx, s, anaView, "ana")
	if err != nil || got.Status != TakeoverActive || got.Actor != "ana" || got.ID == "" || got.StartedAt == nil {
		t.Fatalf("take %+v %v", got, err)
	}
	if !w1.Controls() || w2.Controls() {
		t.Fatal("control went to the wrong viewer")
	}
	if _, err := ve.v.Take(ctx, s, beaView, "bea"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("a second person: %v", err)
	}
	// The person's own lease moves to the connection that asks.
	w3 := ve.attach(s, anaView2, "ana")
	if _, err := ve.v.Take(ctx, s, anaView2, "ana"); err != nil {
		t.Fatal(err)
	}
	if w1.Controls() || !w3.Controls() || ve.holder(s) != anaView2 {
		t.Fatal("the lease did not move")
	}
	if cur, err := ve.v.Current(ctx, s); err != nil || cur.ID != got.ID || cur.Actor != "ana" {
		t.Fatalf("current %+v %v", cur, err)
	}
	events, _, _ := ve.log.take()
	if len(events) != 1 || !events[0].Started || events[0].Actor != "ana" || events[0].Screen != s {
		t.Fatalf("audit %+v", events)
	}

	// Returning ends it; the agent's references go stale.
	ret, err := ve.v.Return(ctx, s, "ana")
	if err != nil || ret.Status != TakeoverEnded || ret.Outcome != TakeoverReturned {
		t.Fatalf("return %+v %v", ret, err)
	}
	if w3.Controls() || ve.holder(s) != "" {
		t.Fatal("still in control")
	}
	events, pokes, inv := ve.log.take()
	if !slices.Equal(ends(events), []string{"ana returned: returned by ana"}) || len(pokes) != 0 || !slices.Equal(inv, []string{c.ID}) {
		t.Fatalf("audit %+v pokes %v invalidated %v", events, pokes, inv)
	}
	if _, err := ve.v.Return(ctx, s, "ana"); !errors.Is(err, ErrNoLease) {
		t.Fatalf("return twice: %v", err)
	}
	if _, err := ve.v.Cancel(ctx, s, "ana"); !errors.Is(err, ErrNoLease) {
		t.Fatalf("cancel nothing: %v", err)
	}

	// Cancelling ends it too.
	if _, err := ve.v.Take(ctx, s, beaView, "bea"); err != nil {
		t.Fatal(err)
	}
	if got, err := ve.v.Cancel(ctx, s, "bea"); err != nil || got.Outcome != TakeoverCancelled || w2.Controls() {
		t.Fatalf("cancel %+v %v", got, err)
	}
	if events, _, _ := ve.log.take(); !slices.Equal(ends(events), []string{"bea cancelled: cancelled by bea"}) {
		t.Fatalf("audit %+v", events)
	}

	// A viewer that disconnects lets go of its lease.
	if _, err := ve.v.Take(ctx, s, anaView2, "ana"); err != nil {
		t.Fatal(err)
	}
	w3.Close(ctx)
	w3.Close(ctx) // closing twice is harmless
	if last := ve.last(c.ID); last.Status != TakeoverEnded || last.Outcome != TakeoverCancelled {
		t.Fatalf("after disconnect %+v", last)
	}
	if events, _, _ := ve.log.take(); !slices.Equal(ends(events), []string{"ana cancelled: the viewer disconnected"}) {
		t.Fatalf("audit %+v", events)
	}
	if _, err := ve.v.Take(ctx, s, anaView2, "ana"); !errors.Is(err, ErrNoViewer) {
		t.Fatalf("a closed viewer: %v", err)
	}

	// Input keeps a lease; none for handoff_timeout expires it.
	if _, err := ve.v.Take(ctx, s, anaView, "ana"); err != nil {
		t.Fatal(err)
	}
	ve.clk.advance(40 * time.Second)
	w1.Input()
	ve.clk.advance(40 * time.Second)
	time.Sleep(20 * time.Millisecond) // a few ticks
	if !w1.Controls() {
		t.Fatal("expired despite input")
	}
	ve.clk.advance(30 * time.Second)
	eventually(t, "the lease to expire", func() bool { return !w1.Controls() })
	if last := ve.last(c.ID); last.Outcome != TakeoverExpired {
		t.Fatalf("after expiry %+v", last)
	}
	if events, _, _ := ve.log.take(); !slices.Equal(ends(events), []string{"ana expired: no input for 1m0s"}) {
		t.Fatalf("audit %+v", events)
	}

	// A lease the store ended (its bot's delivery was cancelled) is let go.
	got, err = ve.v.Take(ctx, s, anaView, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ve.st.EndTakeover(ctx, got.ID, TakeoverExpired, ve.clk.now(), TakeoverActive); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the hub to let go", func() bool { return !w1.Controls() })
	if events, _, _ := ve.log.take(); !slices.Equal(ends(events), []string{"ana expired: the bot's request ended"}) {
		t.Fatalf("audit %+v", events)
	}

	// A lease nobody here holds (taken before a restart, or elsewhere) is
	// still returned and audited.
	if _, err := ve.st.TakeControl(ctx, c.ID, "ana", ve.clk.now()); err != nil {
		t.Fatal(err)
	}
	if got, err := ve.v.Current(ctx, s); err != nil || got.Actor != "ana" {
		t.Fatalf("current %+v %v", got, err)
	}
	if _, err := ve.v.Return(ctx, s, "ana"); err != nil {
		t.Fatal(err)
	}
	events, _, inv = ve.log.take()
	if !slices.Equal(ends(events), []string{"ana returned: returned by ana"}) || events[0].Screen.Computer != c.ID || !slices.Equal(inv, []string{c.ID}) {
		t.Fatalf("audit %+v invalidated %v", events, inv)
	}
	w1.Close(ctx)
	w2.Close(ctx)
}

func TestViewersHandoff(t *testing.T) {
	ve := newViewersEnv(t, time.Minute)
	ctx := context.Background()
	owner := ve.bot("scout", "web")
	c, err := ve.m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	s := ComputerScreen(c)
	main, err := ve.st.MainBotThread(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	// park runs a turn that hands the browser over and ends.
	park := func(body string) *store.BotDelivery {
		t.Helper()
		d := &store.BotDelivery{}
		m := &store.BotMessage{BotID: owner.ID, Role: store.BotMessageIn, Body: body, OriginKind: "person", Actor: "ana"}
		if err := ve.st.PostBotMessage(ctx, store.BotPost{Thread: main, Message: m, Delivery: d}); err != nil {
			t.Fatal(err)
		}
		cl, err := ve.st.ClaimBotTurn(ctx, owner.ID, store.BotClaimLimits{MaxThreads: 1, MaxMerge: 1, MaxBytes: 1 << 20})
		if err != nil || cl == nil || cl.TurnID != d.ID {
			t.Fatalf("claim %+v %v", cl, err)
		}
		if err := ve.st.StartBotTurn(ctx, cl.TurnID); err != nil {
			t.Fatal(err)
		}
		if err := ve.st.RequestTakeover(ctx, &store.TakeoverRow{ComputerID: c.ID, RequestedBy: owner.ID, DeliveryID: d.ID, Tab: "t_1", Message: "Solve it"}); err != nil {
			t.Fatal(err)
		}
		if err := ve.st.FinishBotTurn(ctx, store.BotTurnEnd{TurnID: cl.TurnID, ThreadID: main.ID, Status: store.DeliveryCompleted}); err != nil {
			t.Fatal(err)
		}
		return d
	}
	status := func(d *store.BotDelivery) string {
		t.Helper()
		got, err := ve.st.GetBotDelivery(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Status
	}

	d := park("log in to the portal")
	if st := status(d); st != store.DeliveryWaiting {
		t.Fatalf("delivery %s", st)
	}
	req, err := ve.v.Current(ctx, s)
	if err != nil || req.Status != TakeoverRequested || req.Delivery != d.ID || req.Tab != "t_1" || req.Message != "Solve it" || req.RequestedBy != owner.ID {
		t.Fatalf("request %+v %v", req, err)
	}

	// A lost lease files the bot's request again: it still waits.
	w := ve.attach(s, anaView, "ana")
	if _, err := ve.v.Take(ctx, s, anaView, "ana"); err != nil {
		t.Fatal(err)
	}
	w.Close(ctx)
	again, err := ve.v.Current(ctx, s)
	if err != nil || again.Status != TakeoverRequested || again.Delivery != d.ID || again.ID == req.ID || status(d) != store.DeliveryWaiting {
		t.Fatalf("after disconnect %+v %v", again, err)
	}

	// Handing it back resumes the delivery and wakes the bot.
	w = ve.attach(s, anaView2, "ana")
	if _, err := ve.v.Take(ctx, s, anaView2, "ana"); err != nil {
		t.Fatal(err)
	}
	ve.log.take()
	if got, err := ve.v.Return(ctx, s, "ana"); err != nil || got.Outcome != TakeoverReturned {
		t.Fatalf("return %+v %v", got, err)
	}
	if _, pokes, inv := ve.log.take(); !slices.Equal(pokes, []string{owner.ID}) || !slices.Equal(inv, []string{c.ID}) {
		t.Fatalf("pokes %v invalidated %v", pokes, inv)
	}
	if st := status(d); st != store.DeliveryQueued {
		t.Fatalf("delivery %s", st)
	}
	cl, err := ve.st.ClaimBotTurn(ctx, owner.ID, store.BotClaimLimits{MaxThreads: 1, MaxMerge: 1, MaxBytes: 1 << 20})
	if err != nil || cl == nil || cl.TurnID != d.ID {
		t.Fatalf("claim the resumed delivery %+v %v", cl, err)
	}
	if err := ve.st.StartBotTurn(ctx, cl.TurnID); err != nil {
		t.Fatal(err)
	}
	if err := ve.st.FinishBotTurn(ctx, store.BotTurnEnd{TurnID: cl.TurnID, ThreadID: main.ID, Status: store.DeliveryCompleted}); err != nil {
		t.Fatal(err)
	}

	// A request nobody took can be answered straight away, too.
	d2 := park("pay the invoice")
	if _, err := ve.v.Return(ctx, s, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, pokes, inv := ve.log.take(); !slices.Equal(pokes, []string{owner.ID}) || len(inv) != 0 {
		t.Fatalf("pokes %v invalidated %v", pokes, inv)
	}
	if st := status(d2); st != store.DeliveryQueued {
		t.Fatalf("delivery %s", st)
	}
	cl, err = ve.st.ClaimBotTurn(ctx, owner.ID, store.BotClaimLimits{MaxThreads: 1, MaxMerge: 1, MaxBytes: 1 << 20})
	if err != nil || cl == nil {
		t.Fatal(err)
	}
	if err := ve.st.StartBotTurn(ctx, cl.TurnID); err != nil {
		t.Fatal(err)
	}
	if err := ve.st.FinishBotTurn(ctx, store.BotTurnEnd{TurnID: cl.TurnID, ThreadID: main.ID, Status: store.DeliveryCompleted}); err != nil {
		t.Fatal(err)
	}

	// Cancelling while holding it cancels the delivery that asked.
	d3 := park("file the report")
	if _, err := ve.v.Take(ctx, s, anaView2, "ana"); err != nil {
		t.Fatal(err)
	}
	if got, err := ve.v.Cancel(ctx, s, "ana"); err != nil || got.Outcome != TakeoverCancelled || w.Controls() {
		t.Fatalf("cancel %+v %v", got, err)
	}
	if st := status(d3); st != store.DeliveryCancelled {
		t.Fatalf("delivery %s", st)
	}
	if _, err := ve.v.Current(ctx, s); !errors.Is(err, ErrNoLease) {
		t.Fatalf("current: %v", err)
	}
}

func TestViewersSessionDesktop(t *testing.T) {
	ve := newViewersEnv(t, time.Minute)
	ctx := context.Background()
	s := SessionScreen("s_1")
	if s.Key != "session:s_1" || s.Computer != "" || s.Session != "s_1" {
		t.Fatalf("screen %+v", s)
	}
	w1 := ve.attach(s, anaView, "ana")
	w2 := ve.attach(s, beaView, "bea")
	if _, err := ve.v.Current(ctx, s); !errors.Is(err, ErrNoLease) {
		t.Fatalf("current: %v", err)
	}
	if _, err := ve.v.Return(ctx, s, "ana"); !errors.Is(err, ErrNoLease) {
		t.Fatalf("return: %v", err)
	}
	got, err := ve.v.Take(ctx, s, anaView, "ana")
	if err != nil || got.Status != TakeoverActive || got.Actor != "ana" || got.ID != "" || !w1.Controls() {
		t.Fatalf("take %+v %v", got, err)
	}
	if cur, err := ve.v.Current(ctx, s); err != nil || cur.Actor != "ana" || cur.Status != TakeoverActive {
		t.Fatalf("current %+v %v", cur, err)
	}
	if _, err := ve.v.Take(ctx, s, beaView, "bea"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("a second person: %v", err)
	}
	// No bot waits on a session desktop: cancelling hands it back.
	if got, err := ve.v.Cancel(ctx, s, "ana"); err != nil || got.Status != TakeoverEnded || got.Outcome != TakeoverReturned || got.EndedAt == nil || w1.Controls() {
		t.Fatalf("cancel %+v %v", got, err)
	}
	if _, err := ve.v.Take(ctx, s, beaView, "bea"); err != nil {
		t.Fatal(err)
	}
	ve.clk.advance(2 * time.Minute)
	eventually(t, "the lease to expire", func() bool { return !w2.Controls() })
	if _, err := ve.v.Take(ctx, s, beaView, "bea"); err != nil {
		t.Fatal(err)
	}
	w2.Close(ctx)
	events, _, inv := ve.log.take()
	if !slices.Equal(ends(events), []string{"ana returned: returned by ana", "bea expired: no input for 1m0s", "bea cancelled: the viewer disconnected"}) ||
		events[0].Screen != s || len(inv) != 0 {
		t.Fatalf("audit %+v invalidated %v", events, inv)
	}
	w1.Close(ctx)
	if id := ve.holder(s); id != "" {
		t.Fatalf("holder %q", id)
	}
}

func TestViewersRestartAndShutdown(t *testing.T) {
	e := newEnv(t, 4)
	e.run()
	ve := &venv{env: e, log: &leaseLog{}}
	ctx := context.Background()
	c, err := e.m.Ensure(ctx, e.bot("scout", "web"))
	if err != nil {
		t.Fatal(err)
	}
	s := ComputerScreen(c)

	ve.v = ve.hub(time.Minute)
	if _, err := ve.v.Attach(ctx, s, anaView, "ana"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("before Run: %v", err)
	}
	if ve.v.Name() != "viewers" {
		t.Fatal(ve.v.Name())
	}

	// A lease a restart cut is let go: its connection is gone.
	if _, err := e.st.TakeControl(ctx, c.ID, "ana", e.clk.now()); err != nil {
		t.Fatal(err)
	}
	stop := ve.runHub(ve.v)
	if last := ve.last(c.ID); last.Status != TakeoverEnded || last.Outcome != TakeoverCancelled {
		t.Fatalf("after restart %+v", last)
	}
	if events, _, _ := ve.log.take(); !slices.Equal(ends(events), []string{"ana cancelled: the daemon restarted"}) {
		t.Fatalf("audit %+v", events)
	}

	// Store failures surface, or are logged where nobody waits.
	boom := errors.New("boom")
	w := ve.attach(s, anaView, "ana")
	e.fs.set("TakeControl", boom)
	if _, err := ve.v.Take(ctx, s, anaView, "ana"); !errors.Is(err, boom) {
		t.Fatalf("take: %v", err)
	}
	e.fs.set("TakeControl", nil)
	for _, m := range []string{"ReturnTakeover", "CancelTakeover", "OpenTakeover"} {
		e.fs.set(m, boom)
	}
	if _, err := ve.v.Return(ctx, s, "ana"); !errors.Is(err, boom) {
		t.Fatalf("return: %v", err)
	}
	if _, err := ve.v.Cancel(ctx, s, "ana"); !errors.Is(err, boom) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := ve.v.Current(ctx, s); !errors.Is(err, boom) {
		t.Fatalf("current: %v", err)
	}
	for _, m := range []string{"ReturnTakeover", "CancelTakeover"} {
		e.fs.set(m, nil)
	}
	// The check cannot read the lease: it keeps it.
	if _, err := ve.v.Take(ctx, s, anaView, "ana"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if !w.Controls() {
		t.Fatal("lost the lease on a read error")
	}
	e.fs.set("OpenTakeover", nil)
	// A release the store refuses still takes control away.
	e.fs.set("ReleaseTakeover", boom)
	w.Close(ctx)
	if w.Controls() {
		t.Fatal("still in control")
	}
	e.fs.set("ReleaseTakeover", nil)
	if _, err := ve.v.Return(ctx, s, "ana"); err != nil {
		t.Fatal(err)
	}

	// A hub that cannot list or release the cut leases still starts.
	if _, err := e.st.TakeControl(ctx, c.ID, "ana", e.clk.now()); err != nil {
		t.Fatal(err)
	}
	e.fs.set("ListActiveTakeovers", boom)
	ve.runHub(ve.hub(time.Minute))
	e.fs.set("ListActiveTakeovers", nil)
	e.fs.set("ReleaseTakeover", boom)
	ve.runHub(ve.hub(time.Minute))
	e.fs.set("ReleaseTakeover", nil)
	if last := ve.last(c.ID); last.Status != TakeoverActive {
		t.Fatalf("released anyway %+v", last)
	}

	// After shutdown, nothing is served.
	stop()
	if _, err := ve.v.Attach(ctx, s, anaView2, "ana"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("after shutdown: %v", err)
	}
	// A caller gives up on a hub that does not answer.
	busy := ve.hub(time.Minute)
	close(busy.started)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := busy.Holder(cctx, s); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	close(busy.done)
	if _, err := busy.Holder(ctx, s); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("shut down: %v", err)
	}
}

func (f *failStore) TakeControl(ctx context.Context, id, actor string, now time.Time) (*store.TakeoverRow, error) {
	if err := f.err("TakeControl"); err != nil {
		return nil, err
	}
	return f.Store.TakeControl(ctx, id, actor, now)
}

func (f *failStore) ReturnTakeover(ctx context.Context, id, actor string, now time.Time) (*store.TakeoverRow, bool, error) {
	if err := f.err("ReturnTakeover"); err != nil {
		return nil, false, err
	}
	return f.Store.ReturnTakeover(ctx, id, actor, now)
}

func (f *failStore) CancelTakeover(ctx context.Context, id, actor, outcome, reason string, now time.Time) (*store.TakeoverRow, error) {
	if err := f.err("CancelTakeover"); err != nil {
		return nil, err
	}
	return f.Store.CancelTakeover(ctx, id, actor, outcome, reason, now)
}

func (f *failStore) ReleaseTakeover(ctx context.Context, id, outcome string, now time.Time) (*store.TakeoverRow, *store.TakeoverRow, error) {
	if err := f.err("ReleaseTakeover"); err != nil {
		return nil, nil, err
	}
	return f.Store.ReleaseTakeover(ctx, id, outcome, now)
}

func (f *failStore) ListActiveTakeovers(ctx context.Context) ([]*store.TakeoverRow, error) {
	if err := f.err("ListActiveTakeovers"); err != nil {
		return nil, err
	}
	return f.Store.ListActiveTakeovers(ctx)
}

func TestViewersDefaults(t *testing.T) {
	e := newEnv(t, 4)
	e.run()
	ctx := context.Background()
	c, err := e.m.Ensure(ctx, e.bot("scout", "web"))
	if err != nil {
		t.Fatal(err)
	}
	ve := &venv{env: e, log: &leaseLog{}}
	ve.v = NewViewers(ViewerOptions{Store: e.st})
	if ve.v.o.Tick != DefaultViewerTick || ve.v.o.Timeout != 30*time.Minute {
		t.Fatalf("defaults %+v", ve.v.o)
	}
	ve.runHub(ve.v)
	s := ComputerScreen(c)
	ve.attach(s, anaView, "ana")
	if _, err := ve.v.Take(ctx, s, anaView, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := ve.v.Return(ctx, s, "ana"); err != nil {
		t.Fatal(err)
	}

	// A driver that cannot drop its references is logged, not fatal.
	ve.v = NewViewers(ViewerOptions{Store: e.st, Invalidate: func(context.Context, string) error { return errors.New("boom") },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ve.runHub(ve.v)
	ve.attach(s, anaView2, "ana")
	if _, err := ve.v.Take(ctx, s, anaView2, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := ve.v.Return(ctx, s, "ana"); err != nil {
		t.Fatal(err)
	}
	if s := ComputerScreen(&Computer{ID: "c_1", OwnerKind: store.ComputerOwnerSession, OwnerID: "s_1"}); s.Session != "s_1" || s.Bot != "" {
		t.Fatalf("session computer %+v", s)
	}
}
