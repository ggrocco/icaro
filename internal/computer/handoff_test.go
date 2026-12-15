package computer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/mcp"
	"icaro/internal/store"
)

func TestBrowserHandoff(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	callers := &fakeCallers{c: be.c, has: true}
	srv := mcp.NewServer("icaro", "test", "")
	RegisterBrowserTools(srv, be.b, callers)
	cl := mcp.InProcess(srv, mcp.Caller{})
	tab := be.form()
	stale := be.ref(tab, 53)

	// Bad messages are refused before anything moves.
	for _, msg := range []string{"", "   ", strings.Repeat("x", MaxHandoffMessage+1), "solve\x1bthis"} {
		if _, err := be.b.Handoff(ctx, be.c, tab, msg); err == nil {
			t.Errorf("message %q accepted", msg)
		}
	}
	if _, err := be.b.Handoff(ctx, Caller{Owner: be.c.Owner, Thread: be.c.Thread}, tab, "help"); err == nil {
		t.Fatal("a handoff outside a turn")
	}
	if n := be.fc.calledN("Target.activateTarget"); n != 0 {
		t.Fatalf("activated %d times", n)
	}

	// The tab comes to the front and a request waits for a person, with
	// the daemon's secrets redacted from the agent's message.
	res, text := call(t, cl, ToolBrowserHandoff, map[string]any{"tab": tab, "message": "Solve the captcha, then type " + testSecret})
	if res.IsError || text != handoffNote {
		t.Fatalf("handoff %s", text)
	}
	if n := be.fc.calledN("Target.activateTarget"); n != 1 {
		t.Fatalf("activated %d times", n)
	}
	comp, err := be.st.GetComputerByOwner(ctx, store.ComputerOwnerBot, be.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	req, err := be.st.OpenTakeover(ctx, comp.ID)
	if err != nil || req.Status != store.TakeoverRequested || req.DeliveryID != "d_1" || req.Tab != tab || req.RequestedBy != be.owner.ID ||
		strings.Contains(req.Message, testSecret) || !strings.HasPrefix(req.Message, "Solve the captcha") {
		t.Fatalf("request %+v %v", req, err)
	}
	// One request at a time.
	res, text = call(t, cl, ToolBrowserHandoff, map[string]any{"tab": tab, "message": "again"})
	if !res.IsError || !strings.Contains(text, "already") {
		t.Fatalf("second handoff %s", text)
	}
	// An unknown tab is refused by the tab's own checks.
	if _, err := be.b.Handoff(ctx, be.c, "tab_none", "help"); !errors.Is(err, ErrNoTab) {
		t.Fatalf("unknown tab: %v", err)
	}

	// While a person holds the lease, every tool is refused.
	if _, err := be.st.TakeControl(ctx, comp.ID, "ana", be.clk.now()); err != nil {
		t.Fatal(err)
	}
	res, text = call(t, cl, ToolBrowserTabs, nil)
	if !res.IsError || !strings.Contains(text, "person_has_control") {
		t.Fatalf("held: %s", text)
	}
	if _, _, err := be.st.ReturnTakeover(ctx, comp.ID, "ana", be.clk.now()); err != nil {
		t.Fatal(err)
	}

	// Handed back, the agent's references are stale: the person may have
	// changed the page.
	if err := be.b.Invalidate(ctx, comp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.Hover(ctx, be.c, tab, stale); !errors.Is(err, ErrStale) {
		t.Fatalf("a reference from before: %v", err)
	}
	if _, err := be.b.Hover(ctx, be.c, tab, be.ref(tab, 53)); err != nil {
		t.Fatalf("a fresh reference: %v", err)
	}
	// A computer without a driver has nothing to invalidate.
	if err := be.b.Invalidate(ctx, "c_none"); err != nil {
		t.Fatal(err)
	}
	if err := NewBrowsers(BrowserOptions{Computers: be.m}).Invalidate(ctx, comp.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("not started: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := be.b.Invalidate(cctx, comp.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}
