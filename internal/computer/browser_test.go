package computer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"icaro/internal/store"
)

// benv is a browser driver over a manager env and a fake Chrome.
type benv struct {
	*env
	ws    *fakeWorkspaces
	fc    *fakeChrome
	b     *Browsers
	owner Owner
	c     Caller
}

type fixedSecrets []string

func (s fixedSecrets) Values(context.Context) ([]string, error) { return s, nil }

const testSecret = "hunter2-secret"

func newBrowserEnv(t *testing.T) *benv {
	t.Helper()
	e := newEnv(t, 4)
	e.run()
	be := &benv{env: e, fc: newFakeChrome(t), ws: &fakeWorkspaces{root: t.TempDir()}}
	be.b = NewBrowsers(BrowserOptions{Computers: e.m, Store: e.fs, Dial: be.fc.dial, Secrets: fixedSecrets{testSecret}, Workspaces: be.ws,
		CallTimeout: 5 * time.Second, Now: e.clk.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	be.runBrowsers()
	be.owner = e.bot("scout", "web")
	be.c = Caller{Owner: Bot(be.owner.ID), Thread: "th_a", Delivery: "d_1"}
	be.fc.mu.Lock()
	be.fc.downloadDir, be.fc.uploadDir = e.lay.BotDownloads(be.owner.ID), e.lay.BotUploads(be.owner.ID)
	be.fc.mu.Unlock()
	be.shopDocs()
	return be
}

func (be *benv) runBrowsers() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = be.b.Run(ctx); close(done) }()
	<-be.b.started
	be.t.Cleanup(func() { cancel(); <-done })
}

const shopURL = "https://shop.test/?token=abc"

// shopDocs are the pages the tests visit.
func (be *benv) shopDocs() {
	checked := node("8", "1", "checkbox", "Remember me", 16)
	checked.Properties = []axProperty{prop("checked", true), prop("disabled", true), prop("focused", false)}
	heading := node("2", "1", "heading", "Welcome", 10, "2t")
	heading.Properties = []axProperty{prop("level", 2)}
	email := node("4", "1", "textbox", "Email", 13)
	email.Value = str("pat@example.com")
	pw := node("5", "1", "textbox", "Password", 14)
	pw.Value = str("pw-value")
	pin := node("6", "1", "textbox", "PIN", 15)
	pin.Value = str("••••")
	ignored := node("9", "1", "button", "Hidden", 18)
	ignored.Ignored = true
	be.fc.doc(shopURL, &fakeDoc{
		title:  "Shop " + testSecret,
		frames: []frameRef{{id: "F1", url: "https://pay.test/frame"}, {id: "F2", url: "https://ads.test/"}},
		nodes: map[string][]axNode{
			"": {
				node("1", "", "RootWebArea", "Shop", 1, "2", "3", "4", "5", "6", "8", "7", "9", "10"),
				heading,
				node("2t", "2", "StaticText", "Welcome", 11),
				node("3", "1", "link", "Cart", 12),
				email, pw, pin, checked,
				node("7", "1", "button", "Below the fold", 17),
				ignored,
				node("10", "1", "StaticText", "Free shipping", 19),
			},
			"F1": {node("1", "", "RootWebArea", "", 1, "2"), node("2", "1", "button", "Pay", 30)},
		},
		boxes: map[int64][]float64{10: quad(0, 0, 200, 20), 12: quad(0, 30, 50, 50), 13: quad(0, 60, 100, 80), 14: quad(0, 90, 100, 110),
			15: quad(0, 120, 100, 140), 16: quad(0, 150, 20, 170), 17: quad(0, 900, 100, 920), 30: quad(10, 10, 60, 30)},
		attrs: map[int64][]string{13: {"type", "email"}, 14: {"type", "password"}},
	})
	be.fc.doc("https://shop.test/next", &fakeDoc{title: "Next", nodes: map[string][]axNode{"": {
		node("1", "", "RootWebArea", "Next", 1, "2", "3"), node("2", "1", "link", "Checkout", 40), node("3", "1", "StaticText", "Ready to pay", 41),
	}}, boxes: map[int64][]float64{40: quad(0, 30, 50, 50)}})
}

func (be *benv) open(c Caller, url string) *ActionResult {
	be.t.Helper()
	res, err := be.b.Open(context.Background(), c, url)
	if err != nil {
		be.t.Fatalf("open %s: %v", url, err)
	}
	return res
}

func (be *benv) snapshot(tab string) string {
	be.t.Helper()
	text, _, err := be.b.Snapshot(context.Background(), be.c, tab)
	if err != nil {
		be.t.Fatalf("snapshot: %v", err)
	}
	return text
}

func (be *benv) tabs(c Caller) []TabInfo {
	be.t.Helper()
	tabs, err := be.b.Tabs(context.Background(), c)
	if err != nil {
		be.t.Fatalf("tabs: %v", err)
	}
	return tabs
}

func (be *benv) tabRow(id string) *store.ComputerTabRow {
	be.t.Helper()
	c, err := be.m.Get(context.Background(), be.owner)
	if err != nil {
		be.t.Fatal(err)
	}
	rows, err := be.st.ListComputerTabs(context.Background(), c.ID)
	if err != nil {
		be.t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// eventually polls cond for up to five seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBrowserReadAndNavigate(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	res := be.open(be.c, shopURL)
	tab := res.Tab
	if !strings.HasPrefix(tab, "t_") || res.URL != "https://shop.test/?token=[redacted]" || res.Title != "Shop "+testSecret || !res.Changed || res.Error != "" {
		t.Fatalf("open %+v", res)
	}
	if tabs := be.tabs(be.c); len(tabs) != 1 || tabs[0] != (TabInfo{Tab: tab, Title: "Shop " + testSecret, Origin: "https://shop.test", URL: "https://shop.test/", State: "open"}) {
		t.Fatalf("tabs %+v", tabs)
	}
	// The store keeps the URL without its query.
	if row := be.tabRow(tab); row.URL != "https://shop.test/" || row.TargetID != "T1" || row.ThreadID != "th_a" {
		t.Fatalf("row %+v", row)
	}

	want := `page https://shop.test/?token=[redacted]  "Shop ***"   rev 1
@1:0:10 heading "Welcome" level=2
@1:0:12 link "Cart"
@1:0:13 textbox "Email" value="pat@example.com"
@1:0:14 textbox "Password"
@1:0:15 textbox "PIN"
@1:0:16 checkbox "Remember me" disabled checked
@1:1:30 button "Pay"
@1:0:17 button "Below the fold"
@1:0:19 text "Free shipping"
(1 frames not shown)
dialog: none   challenge: none
`
	text, url, err := be.b.Snapshot(ctx, be.c, tab)
	if err != nil || text != want || url != shopURL {
		t.Fatalf("snapshot %v %q:\n%s", err, url, text)
	}
	if got := be.snapshot(tab); got != "(page unchanged)   rev 1\n" {
		t.Fatalf("second snapshot %q", got)
	}
	// The settle check runs in an isolated world, never the page's.
	if p := be.fc.lastCall("Runtime.callFunctionOn"); p["executionContextId"] != float64(42) || p["awaitPromise"] != true {
		t.Fatalf("settle %+v", p)
	}

	// An element's screenshot is clipped to its box on the page.
	png, url, err := be.b.Screenshot(ctx, be.c, tab, "@1:0:12")
	if err != nil || string(png) != `png:{"height":20,"scale":1,"width":50,"x":0,"y":80}` || url != shopURL {
		t.Fatalf("element screenshot %q %q %v", png, url, err)
	}
	if png, _, err := be.b.Screenshot(ctx, be.c, tab, ""); err != nil || string(png) != "png:null" {
		t.Fatalf("viewport screenshot %q %v", png, err)
	}
	// A snapshot's image is the viewport, scaled down to 1280 pixels wide.
	if v, err := be.b.SnapshotImage(ctx, be.c, tab, true); err != nil || string(v.Image) != "png:null" || v.NoImage != "" || v.URL != shopURL ||
		!strings.Contains(v.Text, "(page unchanged)") {
		t.Fatalf("snapshot image %+v %v", v, err)
	}
	be.fc.mu.Lock()
	be.fc.viewW = 2560
	be.fc.mu.Unlock()
	if v, err := be.b.SnapshotImage(ctx, be.c, tab, true); err != nil || string(v.Image) != `png:{"height":800,"scale":0.5,"width":2560,"x":0,"y":50}` {
		t.Fatalf("a wide viewport %+v %v", v, err)
	}
	if v, err := be.b.SnapshotImage(ctx, be.c, tab, false); err != nil || v.Image != nil {
		t.Fatalf("no image asked for %+v %v", v, err)
	}
	be.fc.setFail("Page.getLayoutMetrics", "boom")
	if _, err := be.b.SnapshotImage(ctx, be.c, tab, true); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("metrics fail: %v", err)
	}
	be.fc.setFail("Page.getLayoutMetrics", "")
	be.fc.setFail("Page.captureScreenshot", "boom")
	if _, err := be.b.SnapshotImage(ctx, be.c, tab, true); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("capture fails: %v", err)
	}
	be.fc.setFail("Page.captureScreenshot", "")

	// A new document: a new revision, and the old references are stale.
	res, err = be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://shop.test/next"})
	if err != nil || !res.Changed || res.Title != "Next" || res.URL != "https://shop.test/next" {
		t.Fatalf("navigate %+v %v", res, err)
	}
	if _, _, err := be.b.Screenshot(ctx, be.c, tab, "@1:0:12"); !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "revision 1") {
		t.Fatalf("stale ref: %v", err)
	}
	if _, _, err := be.b.Screenshot(ctx, be.c, tab, "@2:0:40"); !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "frame") {
		t.Fatalf("a ref before any snapshot of the page: %v", err)
	}
	if got := be.snapshot(tab); !strings.HasPrefix(got, `page https://shop.test/next  "Next"   rev 2`) || !strings.Contains(got, `@2:0:40 link "Checkout"`) {
		t.Fatalf("snapshot after navigate:\n%s", got)
	}
	if _, _, err := be.b.Screenshot(ctx, be.c, tab, "@2:0:41"); !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "no longer") {
		t.Fatalf("an element without a box: %v", err)
	}

	// A move within the document keeps the revision.
	res, err = be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://shop.test/next#pay"})
	if err != nil || res.Changed {
		t.Fatalf("in-document %+v %v", res, err)
	}
	if got := be.snapshot(tab); !strings.Contains(got, "rev 2") {
		t.Fatalf("in-document move changed the revision:\n%s", got)
	}

	// History.
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{Back: true}); err != nil || res.URL != "https://shop.test/next" {
		t.Fatalf("back %+v %v", res, err)
	}
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{Back: true}); err != nil || res.URL != "https://shop.test/?token=[redacted]" || !res.Changed {
		t.Fatalf("back %+v %v", res, err)
	}
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{Forward: true}); err != nil || res.URL != "https://shop.test/next" {
		t.Fatalf("forward %+v %v", res, err)
	}
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{Forward: true}); err != nil {
		t.Fatalf("forward to #pay: %v", err)
	}
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{Forward: true}); !errors.Is(err, ErrBrowserInput) || !strings.Contains(err.Error(), "forward") {
		t.Fatalf("no forward: %v", err)
	}
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{Reload: true}); err != nil || !res.Changed {
		t.Fatalf("reload %+v %v", res, err)
	}
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://down.test/"}); err != nil || res.Error != "the page did not load: net::ERR_NAME_NOT_RESOLVED" {
		t.Fatalf("a page that does not load %+v %v", res, err)
	}
	for _, n := range []Navigation{{}, {URL: "https://x.test/", Back: true}, {URL: "javascript:alert(1)"}, {URL: "file:///etc/passwd"}} {
		if _, err := be.b.Navigate(ctx, be.c, tab, n); !errors.Is(err, ErrBrowserInput) {
			t.Errorf("navigate %+v: %v", n, err)
		}
	}

	// Close forgets the tab.
	if err := be.b.Close(ctx, be.c, tab); err != nil {
		t.Fatal(err)
	}
	if tabs := be.tabs(be.c); len(tabs) != 0 || len(be.fc.targets()) != 0 || be.tabRow(tab) != nil {
		t.Fatalf("after close %+v %v", tabs, be.fc.targets())
	}
	if err := be.b.Close(ctx, be.c, tab); !errors.Is(err, ErrNoTab) {
		t.Fatalf("close twice: %v", err)
	}
	// Each use keeps the computer from going idle.
	if c, _ := be.m.Get(ctx, be.owner); c.LastUsedAt == nil || !c.LastUsedAt.Equal(be.clk.now()) {
		t.Fatalf("last used %+v", c)
	}
}

func TestBrowserWait(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, "https://shop.test/next").Tab
	be.snapshot(tab)
	for _, c := range []Condition{
		{Text: "ready TO pay", Timeout: time.Second},
		{URL: "/next", Timeout: time.Second},
		{Ref: "@1:0:40", Timeout: time.Second},
	} {
		if res, err := be.b.Wait(ctx, be.c, tab, c); err != nil || res.Tab != tab || res.Changed {
			t.Errorf("wait %+v: %+v %v", c, res, err)
		}
	}
	start := time.Now()
	if _, err := be.b.Wait(ctx, be.c, tab, Condition{Text: "never there", Timeout: time.Second}); !errors.Is(err, ErrBrowserInput) || time.Since(start) < time.Second {
		t.Fatalf("a condition that does not hold: %v", err)
	}
	be.fc.setFail("Accessibility.getFullAXTree", "gone")
	if _, err := be.b.Wait(ctx, be.c, tab, Condition{Text: "Ready", Timeout: time.Second}); !errors.Is(err, ErrBrowserInput) {
		t.Fatalf("a tree that cannot be read never holds: %v", err)
	}
	for _, c := range []Condition{{Timeout: time.Second}, {Text: "a", URL: "b", Timeout: time.Second}, {Text: "a"}, {Text: "a", Timeout: time.Hour}} {
		if _, err := be.b.Wait(ctx, be.c, tab, c); !errors.Is(err, ErrBrowserInput) {
			t.Errorf("wait %+v: %v", c, err)
		}
	}
	if _, err := be.b.Wait(ctx, be.c, tab, Condition{Ref: "@9:0:40", Timeout: time.Second}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale wait: %v", err)
	}
	// A caller that gives up ends the wait.
	cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := be.b.Wait(cctx, be.c, tab, Condition{URL: "never", Timeout: 5 * time.Second}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled wait: %v", err)
	}
}

func TestBrowserThreads(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	a := be.open(be.c, shopURL).Tab
	other := Caller{Owner: be.c.Owner, Thread: "th_b"}
	b1 := be.open(other, "about:blank").Tab
	b2 := be.open(other, "https://shop.test/next").Tab
	if tabs := be.tabs(be.c); len(tabs) != 1 || tabs[0].Tab != a {
		t.Fatalf("thread a sees %+v", tabs)
	}
	if tabs := be.tabs(other); len(tabs) != 2 || tabs[0].Tab != b1 || tabs[1].Tab != b2 || tabs[0].URL != "about:blank" {
		t.Fatalf("thread b sees %+v", tabs)
	}
	if _, _, err := be.b.Snapshot(ctx, be.c, b1); !errors.Is(err, ErrNoTab) {
		t.Fatalf("another thread's tab: %v", err)
	}
	if err := be.b.Close(ctx, other, a); !errors.Is(err, ErrNoTab) {
		t.Fatalf("close another thread's tab: %v", err)
	}
	if _, _, err := be.b.Snapshot(ctx, be.c, "t_missing"); !errors.Is(err, ErrNoTab) {
		t.Fatalf("missing tab: %v", err)
	}
}

func TestBrowserFencing(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	acting := be.open(be.c, shopURL).Tab
	reading := be.open(be.c, "https://shop.test/next").Tab

	// The browser exits while an action and a read are in flight: the
	// action is uncertain and its tab fenced; the read just fails.
	be.fc.setHang("Page.navigate", true)
	be.fc.setHang("Accessibility.getFullAXTree", true)
	navErr, readErr := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := be.b.Navigate(ctx, be.c, acting, Navigation{URL: "https://shop.test/pay"})
		navErr <- err
	}()
	go func() {
		_, _, err := be.b.Snapshot(ctx, be.c, reading)
		readErr <- err
	}()
	be.fc.await("Page.navigate", 3)
	be.fc.await("Accessibility.getFullAXTree", 1)
	be.fc.emit("Icaro.browserExited", "", map[string]any{"code": 1})
	if err := <-navErr; !errors.Is(err, ErrUncertain) || !strings.Contains(err.Error(), "the browser exited while browser_navigate") {
		t.Fatalf("action in flight: %v", err)
	}
	if err := <-readErr; !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUncertain) {
		t.Fatalf("read in flight: %v", err)
	}
	tabs := be.tabs(be.c)
	if len(tabs) != 2 || tabs[0].State != "fenced" || tabs[1].State != "closed" {
		t.Fatalf("after exit %+v", tabs)
	}
	if row := be.tabRow(acting); !row.Fenced || row.TargetID != "" {
		t.Fatalf("fenced row %+v", row)
	}
	if _, _, err := be.b.Snapshot(ctx, be.c, acting); !errors.Is(err, ErrFenced) {
		t.Fatalf("a fenced tab takes no op: %v", err)
	}
	if _, _, err := be.b.Snapshot(ctx, be.c, reading); !errors.Is(err, ErrNoTab) || !strings.Contains(err.Error(), "not open now") {
		t.Fatalf("a closed tab: %v", err)
	}

	// The supervisor starts a new browser: unfenced tabs reopen where
	// they were; the fenced one waits for a navigation.
	be.fc.setHang("Page.navigate", false)
	be.fc.setHang("Accessibility.getFullAXTree", false)
	be.fc.restart()
	creates := be.fc.calledN("Target.createTarget")
	be.fc.emit("Icaro.browserStarted", "", map[string]any{})
	be.fc.await("Target.createTarget", creates+1)
	eventually(t, "the read tab to reopen", func() bool { return be.tabs(be.c)[1].State == "open" })
	if got := be.fc.lastCall("Page.navigate"); got["url"] != "https://shop.test/next" {
		t.Fatalf("reopened at %v", got)
	}
	if tabs := be.tabs(be.c); tabs[0].State != "fenced" {
		t.Fatalf("the fenced tab reopened: %+v", tabs)
	}
	if res, err := be.b.Navigate(ctx, be.c, acting, Navigation{Reload: true}); err != nil || !res.Changed || res.URL != "https://shop.test/" {
		t.Fatalf("navigating a fenced tab reopens it at its saved URL: %+v %v", res, err)
	}
	if row := be.tabRow(acting); row.Fenced || row.TargetID == "" {
		t.Fatalf("unfenced row %+v", row)
	}
	if _, err := be.b.Navigate(ctx, be.c, acting, Navigation{Back: true}); err != nil {
		t.Fatalf("back after reopening: %v", err)
	}

	// A closed tab has no history to move in.
	be.fc.emit("Icaro.browserExited", "", map[string]any{"code": 1})
	eventually(t, "tabs to close", func() bool { return be.tabs(be.c)[0].State == "closed" })
	if _, err := be.b.Navigate(ctx, be.c, acting, Navigation{Back: true}); !errors.Is(err, ErrBrowserInput) {
		t.Fatalf("back in a closed tab: %v", err)
	}
	// Closing a closed tab forgets it.
	if err := be.b.Close(ctx, be.c, reading); err != nil {
		t.Fatal(err)
	}
	if tabs := be.tabs(be.c); len(tabs) != 1 {
		t.Fatalf("after closing a closed tab %+v", tabs)
	}
}

func TestBrowserLostBridge(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	queued := be.open(be.c, "https://shop.test/next").Tab

	be.fc.setHang("Page.navigate", true)
	errs := make(chan error, 3)
	go func() {
		_, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://shop.test/pay"})
		errs <- err
	}()
	be.fc.await("Page.navigate", 3)
	// An op queued behind the action on the same tab fails with it.
	go func() {
		_, _, err := be.b.Snapshot(ctx, be.c, tab)
		errs <- err
	}()
	time.Sleep(20 * time.Millisecond)
	be.fc.cut()
	// The queued op fails with the connection, or, when it comes after the
	// connection is gone, meets the fence on a new one.
	var uncertain, other int
	for range 2 {
		switch err := <-errs; {
		case errors.Is(err, ErrUncertain) && strings.Contains(err.Error(), "contact with the computer was lost"):
			uncertain++
		case errors.Is(err, ErrUnavailable), errors.Is(err, ErrFenced):
			other++
		default:
			t.Fatalf("unexpected %v", err)
		}
	}
	if uncertain != 1 || other != 1 {
		t.Fatalf("uncertain %d other %d", uncertain, other)
	}
	if row := be.tabRow(tab); !row.Fenced || row.TargetID != "T1" {
		t.Fatalf("row %+v", row)
	}

	// The next call connects again; the browser kept its tabs.
	be.fc.setHang("Page.navigate", false)
	eventually(t, "a new connection", func() bool {
		tabs, err := be.b.Tabs(ctx, be.c)
		return err == nil && len(tabs) == 2 && tabs[0].State == "fenced" && tabs[1].State == "open"
	})
	if n := be.fc.dialCount(); n < 2 {
		t.Fatalf("dials %d", n)
	}
	if got := be.snapshot(queued); !strings.Contains(got, `link "Checkout"`) {
		t.Fatalf("a kept tab reads after reconnecting (a new session):\n%s", got)
	}
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://shop.test/next"}); err != nil || !res.Changed {
		t.Fatalf("navigate a fenced tab with a target: %+v %v", res, err)
	}
	if row := be.tabRow(tab); row.Fenced {
		t.Fatal("still fenced")
	}
}

func TestBrowserConnectFailures(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	be.fc.mu.Lock()
	be.fc.dialErr = errFake
	be.fc.mu.Unlock()
	if _, err := be.b.Tabs(ctx, be.c); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no connection: %v", err)
	}
	be.fc.mu.Lock()
	be.fc.dialErr = nil
	be.fc.mu.Unlock()
	be.fc.setFail("Target.getTargets", "boom")
	if _, err := be.b.Tabs(ctx, be.c); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("attach failure: %v", err)
	}
	be.fc.setFail("Target.getTargets", "")
	be.fs.set("ListComputerTabs", errFake)
	if _, err := be.b.Tabs(ctx, be.c); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("tabs not loaded: %v", err)
	}
	be.fs.set("ListComputerTabs", nil)
	eventually(t, "a working connection", func() bool { _, err := be.b.Tabs(ctx, be.c); return err == nil })

	// A browser not running yet is waited for when connecting; a command
	// it refuses later is worth another try.
	be.fc.mu.Lock()
	be.fc.down = 2
	be.fc.mu.Unlock()
	discovers, dials := be.fc.calledN("Target.setDiscoverTargets"), be.fc.dialCount()
	be.fc.cut()
	eventually(t, "a new connection", func() bool { _, err := be.b.Tabs(ctx, be.c); return err == nil && be.fc.dialCount() > dials })
	if n := be.fc.calledN("Target.setDiscoverTargets") - discovers; n != 3 {
		t.Fatalf("discover called %d times", n)
	}
	be.fc.mu.Lock()
	be.fc.down = 1
	be.fc.mu.Unlock()
	if _, err := be.b.Open(ctx, be.c, shopURL); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "starting again") {
		t.Fatalf("refused: %v", err)
	}

	// Store failures are logged; the op itself answers.
	be.fs.set("CreateComputerTab", errFake)
	if _, err := be.b.Open(ctx, be.c, shopURL); !errors.Is(err, errFake) {
		t.Fatalf("open without a row: %v", err)
	}
	be.fs.set("CreateComputerTab", nil)
	be.fs.set("UpdateComputerTab", errFake)
	be.fs.set("DeleteComputerTab", errFake)
	tab := be.open(be.c, shopURL).Tab
	if err := be.b.Close(ctx, be.c, tab); err != nil {
		t.Fatal(err)
	}

	// Errors from the computer.
	be.fs.set("UpdateComputerTab", nil)
	be.fs.set("DeleteComputerTab", nil)
	if _, err := be.b.Tabs(ctx, Caller{Owner: Bot("b_missing"), Thread: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no bot: %v", err)
	}
	be.fs.set("GetComputer", errFake)
	if _, err := be.b.Tabs(ctx, be.c); !errors.Is(err, errFake) {
		t.Fatalf("no row: %v", err)
	}
	be.fs.set("GetComputer", nil)
	be.fs.set("OpenTakeover", errFake)
	if _, err := be.b.Tabs(ctx, be.c); !errors.Is(err, errFake) {
		t.Fatalf("takeover unknown: %v", err)
	}
	be.fs.set("OpenTakeover", nil)
}

func TestBrowserOpFailures(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	check := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	be.fc.setFail("Target.createTarget", "no more tabs")
	_, err := be.b.Open(ctx, be.c, shopURL)
	check("create", err, "no more tabs")
	if tabs := be.tabs(be.c); len(tabs) != 0 {
		t.Fatalf("a tab that never opened is forgotten: %+v", tabs)
	}
	be.fc.setFail("Target.createTarget", "")
	be.fc.setFail("Page.enable", "no page")
	_, err = be.b.Open(ctx, be.c, shopURL)
	check("enable", err, "no page")
	be.fc.setFail("Page.enable", "")
	tabs := be.tabs(be.c)
	if len(tabs) != 1 || tabs[0].State != "open" {
		t.Fatalf("a tab with a target stays: %+v", tabs)
	}
	tab := tabs[0].Tab
	be.fc.setFail("Target.attachToTarget", "detached")
	_, err = be.b.Open(ctx, be.c, "about:blank")
	check("attach", err, "detached")
	be.fc.setFail("Target.attachToTarget", "")

	be.fc.setFail("Page.navigate", "nav failed")
	_, err = be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://shop.test/next"})
	check("navigate", err, "nav failed")
	be.fc.setFail("Page.navigate", "")
	for m, n := range map[string]Navigation{"Page.reload": {Reload: true}, "Page.getNavigationHistory": {Back: true}} {
		be.fc.setFail(m, "broken")
		_, err = be.b.Navigate(ctx, be.c, tab, n)
		check(m, err, "broken")
		be.fc.setFail(m, "")
	}
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: shopURL}); err != nil {
		t.Fatal(err)
	}
	be.fc.setFail("Page.navigateToHistoryEntry", "broken")
	_, err = be.b.Navigate(ctx, be.c, tab, Navigation{Back: true})
	check("history entry", err, "broken")
	be.fc.setFail("Page.navigateToHistoryEntry", "")

	// Settling is best effort: a world that cannot be made is waited on
	// twice, then the call goes on.
	be.fc.setFail("Page.createIsolatedWorld", "no world")
	worlds := be.fc.calledN("Page.createIsolatedWorld")
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{Reload: true}); err != nil {
		t.Fatal(err)
	}
	if n := be.fc.calledN("Page.createIsolatedWorld") - worlds; n != 2 {
		t.Fatalf("settle tried %d times", n)
	}
	be.fc.setFail("Page.createIsolatedWorld", "")
	be.fc.setFail("Page.getFrameTree", "no frames")
	_, _, err = be.b.Snapshot(ctx, be.c, tab)
	check("frames", err, "no frames")
	be.fc.setFail("Page.getFrameTree", "")
	be.fc.setFail("Accessibility.getFullAXTree", "no tree")
	_, _, err = be.b.Snapshot(ctx, be.c, tab)
	check("tree", err, "no tree")
	be.fc.setFail("Accessibility.getFullAXTree", "")

	// Without node descriptions, values are left out; without metrics,
	// nothing is in view; without target info, the saved URL is used.
	be.fc.setFail("DOM.describeNode", "gone")
	be.fc.setFail("Page.getLayoutMetrics", "gone")
	be.fc.setFail("Target.getTargetInfo", "gone")
	text := be.snapshot(tab)
	if strings.Contains(text, "pat@example.com") || !strings.HasPrefix(text, `page https://shop.test/  "Shop ***"`) ||
		!strings.Contains(text, "@3:0:10 heading \"Welcome\" level=2\n@3:0:12") {
		t.Fatalf("degraded snapshot:\n%s", text)
	}
	_, _, err = be.b.Screenshot(ctx, be.c, tab, "@3:0:12")
	check("metrics", err, "gone")
	be.fc.setFail("DOM.describeNode", "")
	be.fc.setFail("Page.getLayoutMetrics", "")
	be.fc.setFail("Target.getTargetInfo", "")
	_, _, err = be.b.Screenshot(ctx, be.c, tab, "@3:0:99")
	check("no element", err, "no longer in the page")
	_, _, err = be.b.Screenshot(ctx, be.c, tab, "@3:0:x")
	check("bad ref", err, "not revision:frame:node")
	be.fc.setFail("Page.captureScreenshot", "no pixels")
	_, _, err = be.b.Screenshot(ctx, be.c, tab, "")
	check("capture", err, "no pixels")
	be.fc.setFail("Page.captureScreenshot", "")
	be.fc.setFail("Target.closeTarget", "stuck")
	check("close", be.b.Close(ctx, be.c, tab), "stuck")
	be.fc.setFail("Target.closeTarget", "")
	be.fc.setFail("Page.enable", "no page")
	be.fc.emit("Target.detachedFromTarget", "", map[string]any{"sessionId": "S2"})
	eventually(t, "a failed attach", func() bool {
		_, _, err := be.b.Snapshot(ctx, be.c, tab)
		return err != nil && strings.Contains(err.Error(), "no page")
	})
	be.fc.setFail("Page.enable", "")
	for _, url := range []string{"", "javascript:alert(1)", "chrome://settings", "https://", "%zz"} {
		if _, err := be.b.Open(ctx, be.c, url); !errors.Is(err, ErrBrowserInput) {
			t.Errorf("open %q: %v", url, err)
		}
	}
}

func TestBrowserTimeouts(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	be.b.o.CallTimeout = 200 * time.Millisecond
	be.fc.setHang("Page.navigate", true)
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: "https://shop.test/next"}); !errors.Is(err, ErrUncertain) || !strings.Contains(err.Error(), "did not finish within 200ms") {
		t.Fatalf("an action past its time: %v", err)
	}
	be.fc.setHang("Page.navigate", false)
	be.fc.setHang("Accessibility.getFullAXTree", true)
	if _, _, err := be.b.Snapshot(ctx, be.c, tab); err == nil || errors.Is(err, ErrUncertain) || !strings.Contains(err.Error(), "browser_snapshot did not finish") {
		t.Fatalf("a read past its time: %v", err)
	}
	be.fc.setHang("Accessibility.getFullAXTree", false)
	be.b.o.CallTimeout = 5 * time.Second
	// The tab is not fenced: its ops go on.
	if text := be.snapshot(tab); !strings.Contains(text, "rev") {
		t.Fatalf("after timeouts:\n%s", text)
	}
	// A caller that gives up before the op is taken.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := be.b.Tabs(cctx, be.c); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestBrowserHeld(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	c, _ := be.m.Get(ctx, be.owner)
	tk, err := be.st.TakeControl(ctx, c.ID, "pat", be.clk.now())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := be.b.Snapshot(ctx, be.c, tab); !errors.Is(err, ErrHeld) || !strings.Contains(err.Error(), "person_has_control") {
		t.Fatalf("held: %v", err)
	}
	if _, err := be.b.Tabs(ctx, be.c); !errors.Is(err, ErrHeld) {
		t.Fatalf("held tabs: %v", err)
	}
	if _, err := be.st.EndTakeover(ctx, tk.ID, store.TakeoverReturned, be.clk.now(), store.TakeoverActive); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.Tabs(ctx, be.c); err != nil {
		t.Fatalf("handed back: %v", err)
	}
	// A request a person has not taken yet holds nothing.
	if err := be.st.RequestTakeover(ctx, &store.TakeoverRow{ComputerID: c.ID, RequestedBy: be.owner.ID, Message: "captcha"}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.Tabs(ctx, be.c); err != nil {
		t.Fatalf("requested: %v", err)
	}
}

func TestBrowserEvents(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	be.snapshot(tab)

	// A popup the tab opened joins its thread.
	be.fc.emit("Target.targetCreated", "", map[string]any{"targetInfo": map[string]any{"targetId": "P9", "type": "page", "url": "https://pop.test/x?code=1", "title": "Pop", "openerId": "T1"}})
	// These are not adopted: no known opener, not a page, malformed.
	be.fc.emit("Target.targetCreated", "", map[string]any{"targetInfo": map[string]any{"targetId": "P8", "type": "page", "openerId": "T404"}})
	be.fc.emit("Target.targetCreated", "", map[string]any{"targetInfo": map[string]any{"targetId": "W1", "type": "worker", "openerId": "T1"}})
	be.fc.emit("Target.targetCreated", "", map[string]any{"targetInfo": 7})
	be.fc.emit("Target.targetCreated", "", map[string]any{"targetInfo": map[string]any{"targetId": "P9", "type": "page", "openerId": "T1"}})
	eventually(t, "the popup", func() bool { return len(be.tabs(be.c)) == 2 })
	pop := be.tabs(be.c)[1]
	if pop.URL != "https://pop.test/x" || pop.Title != "Pop" || pop.State != "open" {
		t.Fatalf("popup %+v", pop)
	}
	if tabs := be.tabs(Caller{Owner: be.c.Owner, Thread: "th_b"}); len(tabs) != 0 {
		t.Fatalf("another thread sees the popup: %+v", tabs)
	}
	be.fc.emit("Target.targetInfoChanged", "", map[string]any{"targetInfo": map[string]any{"targetId": "P9", "type": "page", "url": "https://pop.test/two", "title": "Two"}})
	be.fc.emit("Target.targetInfoChanged", "", map[string]any{"targetInfo": 1})
	eventually(t, "the popup's new URL", func() bool { return be.tabs(be.c)[1].Title == "Two" })
	if row := be.tabRow(pop.Tab); row.URL != "https://pop.test/two" {
		t.Fatalf("saved %+v", row)
	}
	be.fc.emit("Target.targetDestroyed", "", map[string]any{"targetId": "P9"})
	be.fc.emit("Target.targetDestroyed", "", map[string]any{"targetId": 9})
	eventually(t, "the popup to close", func() bool { return len(be.tabs(be.c)) == 1 })

	// Dialogs show in the footer.
	be.fc.emit("Page.javascriptDialogOpening", "S2", map[string]any{"type": "confirm", "message": "Leave\nthis page?"})
	eventually(t, "the dialog", func() bool { return strings.Contains(be.snapshot(tab), `dialog: confirm "Leave this page?"`) })
	be.fc.emit("Page.javascriptDialogOpening", "S2", map[string]any{"type": 3})
	be.fc.emit("Page.javascriptDialogClosed", "S2", map[string]any{"result": true})
	eventually(t, "the dialog to close", func() bool { return strings.Contains(be.snapshot(tab), "dialog: none") })

	// A child frame's navigation keeps the revision; a new session is
	// learned from the browser.
	be.fc.emit("Page.frameNavigated", "S2", map[string]any{"frame": map[string]any{"id": "F1", "parentId": "T1"}})
	be.fc.emit("Page.frameNavigated", "S2", map[string]any{"frame": 1})
	be.fc.emit("Target.attachedToTarget", "", map[string]any{"sessionId": "S77", "targetInfo": map[string]any{"targetId": "T1"}})
	be.fc.emit("Target.attachedToTarget", "", map[string]any{"sessionId": 1})
	be.fc.emit("Target.detachedFromTarget", "", map[string]any{"sessionId": 1})
	eventually(t, "the new session", func() bool {
		_, _, err := be.b.Snapshot(ctx, be.c, tab)
		return err != nil && strings.Contains(err.Error(), "Session with given id not found")
	})
	be.fc.emit("Target.detachedFromTarget", "", map[string]any{"sessionId": "S77"})
	eventually(t, "a fresh attach", func() bool { _, _, err := be.b.Snapshot(ctx, be.c, tab); return err == nil })
	if text := be.snapshot(tab); !strings.Contains(text, "rev 1") {
		t.Fatalf("revision moved:\n%s", text)
	}

	// A page the browser closed by itself is forgotten.
	be.fc.mu.Lock()
	delete(be.fc.pages, "T1")
	be.fc.mu.Unlock()
	be.fc.emit("Target.targetDestroyed", "", map[string]any{"targetId": "T1"})
	eventually(t, "the tab to go", func() bool { return len(be.tabs(be.c)) == 0 })
}

func TestBrowserReopenSavedURL(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	// An error page's URL is not one to reopen: about:blank is opened.
	be.fc.emit("Target.targetInfoChanged", "", map[string]any{"targetInfo": map[string]any{"targetId": "T1", "type": "page", "url": "chrome-error://chromewebdata/"}})
	eventually(t, "the error URL", func() bool { return be.tabRow(tab).URL == "chrome-error://chromewebdata/" })
	be.fc.emit("Icaro.browserExited", "", map[string]any{"code": 1})
	eventually(t, "the tab to close", func() bool { return be.tabs(be.c)[0].State == "closed" })
	if res, err := be.b.Navigate(ctx, be.c, tab, Navigation{Reload: true}); err != nil || res.URL != "about:blank" {
		t.Fatalf("reopen %+v %v", res, err)
	}
	if be.fc.calledN("Page.navigate") != 1 {
		t.Fatal("about:blank needs no navigation")
	}
	be.fc.emit("Target.targetInfoChanged", "", map[string]any{"targetInfo": map[string]any{"targetId": "T3", "type": "page", "url": "chrome-error://chromewebdata/"}})
	eventually(t, "the error URL", func() bool { return be.tabRow(tab).URL == "chrome-error://chromewebdata/" })
	be.fc.restart()
	be.fc.emit("Icaro.browserExited", "", map[string]any{"code": 1})
	be.fc.setFail("Target.setDiscoverTargets", "not yet")
	creates := be.fc.calledN("Target.createTarget")
	be.fc.emit("Icaro.browserStarted", "", map[string]any{})
	be.fc.await("Target.createTarget", creates+1)
	if got := be.fc.lastCall("Target.createTarget"); got["url"] != "about:blank" {
		t.Fatalf("reopened at %v", got)
	}
	eventually(t, "the reopened tab", func() bool { return be.tabs(be.c)[0].State == "open" })
}

func TestBrowserRestartsWithTheComputer(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	// A stopped and started computer has a new container and a new
	// browser: the driver is replaced and the tab reopens.
	if err := be.m.Stop(ctx, be.owner); err != nil {
		t.Fatal(err)
	}
	be.fc.restart()
	creates := be.fc.calledN("Target.createTarget")
	tabs := be.tabs(be.c)
	if len(tabs) != 1 || tabs[0].Tab != tab {
		t.Fatalf("tabs %+v", tabs)
	}
	be.fc.await("Target.createTarget", creates+1)
	eventually(t, "the tab to reopen", func() bool { return be.tabs(be.c)[0].State == "open" })
	if n := be.fc.dialCount(); n != 2 {
		t.Fatalf("dials %d", n)
	}
	// A reset forgets the tabs.
	if err := be.m.Reset(ctx, be.owner); err != nil {
		t.Fatal(err)
	}
	if tabs := be.tabs(be.c); len(tabs) != 0 {
		t.Fatalf("after reset %+v", tabs)
	}
}

func TestBrowsersLifecycle(t *testing.T) {
	e := newEnv(t, 2)
	e.run()
	ctx := context.Background()
	owner := e.bot("scout", "web")
	b := NewBrowsers(BrowserOptions{Computers: e.m, Store: e.fs})
	if b.o.CallTimeout != DefaultCallTimeout || b.o.Now == nil || b.o.Log == nil || b.o.Dial == nil {
		t.Fatalf("defaults %+v", b.o)
	}
	b.o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	c := Caller{Owner: Bot(owner.ID), Thread: "th"}
	if _, err := b.Tabs(ctx, c); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "not started") {
		t.Fatalf("before run: %v", err)
	}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = b.Run(rctx); close(done) }()
	<-b.started
	// The default dial bridges to the supervisor; the fake runtime's
	// bridge echoes, which no browser does, so the call times out.
	b.o.CallTimeout = 300 * time.Millisecond
	if _, err := b.Tabs(ctx, c); err == nil {
		t.Fatal("an echo is no browser")
	}
	cancel()
	<-done
	if _, err := b.Tabs(ctx, c); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("after run: %v", err)
	}
}

func TestDialBridge(t *testing.T) {
	e := newEnv(t, 2)
	e.run()
	ctx := context.Background()
	owner := e.bot("scout", "web")
	if _, err := e.m.Ensure(ctx, owner); err != nil {
		t.Fatal(err)
	}
	conn, err := e.m.dialBridge(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = conn.Write([]byte("ping")) }()
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q %v", buf, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	// A bridge that cannot start ends the connection with its error.
	conn, _ = e.m.dialBridge(ctx, e.bot("idle", "web"))
	if _, err := conn.Read(buf); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no running computer: %v", err)
	}
	_ = conn.Close()
}

// failStore methods for the browser store.

func (f *failStore) ListComputerTabs(ctx context.Context, id string) ([]*store.ComputerTabRow, error) {
	if err := f.err("ListComputerTabs"); err != nil {
		return nil, err
	}
	return f.Store.ListComputerTabs(ctx, id)
}

func (f *failStore) CreateComputerTab(ctx context.Context, t *store.ComputerTabRow) error {
	if err := f.err("CreateComputerTab"); err != nil {
		return err
	}
	return f.Store.CreateComputerTab(ctx, t)
}

func (f *failStore) UpdateComputerTab(ctx context.Context, t *store.ComputerTabRow) error {
	if err := f.err("UpdateComputerTab"); err != nil {
		return err
	}
	return f.Store.UpdateComputerTab(ctx, t)
}

func (f *failStore) DeleteComputerTab(ctx context.Context, id string) error {
	if err := f.err("DeleteComputerTab"); err != nil {
		return err
	}
	return f.Store.DeleteComputerTab(ctx, id)
}

func (f *failStore) OpenTakeover(ctx context.Context, id string) (*store.TakeoverRow, error) {
	if err := f.err("OpenTakeover"); err != nil {
		return nil, err
	}
	return f.Store.OpenTakeover(ctx, id)
}
