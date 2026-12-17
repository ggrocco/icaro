package computer

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"icaro/internal/store"
)

const (
	formURL = "https://shop.test/form"
	nextURL = "https://shop.test/next"
)

// shown is the facts of a shown, enabled element, with extra facts.
func shown(extra ...any) map[string]any {
	f := map[string]any{"tag": "button", "visible": true}
	for i := 0; i+1 < len(extra); i += 2 {
		f[extra[i].(string)] = extra[i+1]
	}
	return f
}

// formDoc is a page of elements to act on.
func (be *benv) formDoc() {
	field := func(typ string, attrs ...string) map[string]any {
		return shown("tag", "input", "type", typ, "editable", true, "attrs", append([]string{"type", typ}, attrs...))
	}
	el := func(role, name string, facts map[string]any) *fakeEl {
		return &fakeEl{role: role, name: name, facts: facts}
	}
	els := map[int64]*fakeEl{
		50: {role: "button", name: "Buy", facts: shown(), click: nextURL},
		51: el("button", "Covered", shown()),
		52: {role: "checkbox", name: "Agree", facts: shown("tag", "input", "type", "checkbox", "checked", false), click: "toggle"},
		53: el("button", "Menu", shown()),
		54: {role: "button", name: "Delete", facts: shown(), click: "alert:Sure?"},
		55: {role: "textbox", name: "Email", facts: field("email", "name", "email"), enter: nextURL},
		56: el("textbox", "Password", field("password")),
		57: el("textbox", "Code", field("text", "name", "otp", "maxlength", "6")),
		58: {role: "combobox", name: "Country", facts: shown("tag", "select"), options: []fakeOption{{"br", "Brazil", false}, {"pt", "Portugal", false},
			{"xx", "Closed", true}}},
		59: el("textbox", "When", field("date")),
		60: el("generic", "", shown("tag", "div")),
		61: {role: "LabelText", facts: shown("tag", "label"), label: 52},
		62: {role: "generic", facts: shown("tag", "span"), parent: 53},
		64: el("button", "Framed", shown()),
		65: {role: "button", name: "Ad", facts: shown(), frame: "F9"},
		66: el("button", "Hidden", shown("visible", false)),
		67: el("button", "Off", shown("disabled", true)),
		68: el("button", "Boxless", shown()),
		69: el("button", "Far", shown()),
		70: el("option", "Brazil", shown("tag", "option")),
		71: el("radio", "Express", shown("tag", "input", "type", "radio", "checked", true)),
		72: {role: "link", name: "Docs", facts: shown("tag", "a"), click: "download"},
		73: {role: "link", name: "Slow", facts: shown("tag", "a"), click: "slow:" + nextURL},
		74: el("switch", "Wifi", shown("checked", false)),
		75: el("heading", "Title", shown("tag", "h1")),
		77: el("button", "Blocked", shown()),
		78: {role: "slider", name: "Volume", facts: field("range"), rejects: true},
		79: {role: "textbox", name: "Notes", facts: field("text"), steal: 55},
		80: el("list", "Results", shown("tag", "div")),
		81: el("button", "Gone", nil),
		82: el("generic", "", shown("tag", "div", "throw", true)),
		83: el("button", "Under", shown()),
		84: {role: "checkbox", name: "Go", facts: shown("tag", "input", "type", "checkbox", "checked", false), click: nextURL},
		85: {role: "checkbox", name: "Ask", facts: shown("tag", "input", "type", "checkbox", "checked", false), click: "alert:Really?"},
		86: {role: "checkbox", name: "Once", facts: shown("tag", "input", "type", "checkbox", "checked", false), click: "vanish"},
		87: el("textbox", "Nowhere", field("text")),
		88: el("button", "Odd", shown("garbage", true)),
		89: {role: "link", name: "Report", facts: shown("tag", "a"), click: "download", file: "report.pdf", data: "%PDF report"},
		90: {role: "link", name: "Sneaky", facts: shown("tag", "a"), click: "download", file: "../../etc/" + testSecret + ".txt", data: "s"},
		91: {role: "link", name: "Huge", facts: shown("tag", "a"), click: "download", file: "huge.iso", size: 3 << 20},
		92: {role: "link", name: "Changed mind", facts: shown("tag", "a"), click: "download", file: "x.zip", data: "x", cancel: true},
		// File inputs, hidden as pages hide them, and the buttons that
		// open their choosers.
		93: el("button", "Photo", shown("tag", "input", "type", "file", "visible", false)),
		94: el("button", "Attachments", shown("tag", "input", "type", "file", "multiple", true, "visible", false)),
		95: el("button", "Locked", shown("tag", "input", "type", "file", "disabled", true)),
		96: {role: "button", name: "Attach", facts: shown(), click: "chooser:94:selectMultiple"},
		97: {role: "button", name: "Change photo", facts: shown(), click: "chooser:93:selectSingle"},
		98: {role: "button", name: "Pick a folder", facts: shown(), click: "chooser:0:selectSingle"},
	}
	els[87].steal = -1
	boxes := map[int64][]float64{}
	for i, b := range []int64{50, 51, 53, 54, 55, 56, 57, 58, 59, 64, 66, 67, 0, 70, 72, 73, 74, 75, 77, 78, 79, 83, 87, 88} {
		if b != 0 {
			boxes[b] = quad(0, float64(30*i), 100, float64(30*i+20))
		}
	}
	boxes[52], boxes[61] = quad(0, 720, 20, 740), quad(0, 718, 200, 742)
	boxes[71], boxes[84], boxes[85], boxes[86] = quad(300, 0, 320, 20), quad(300, 30, 320, 50), quad(300, 60, 320, 80), quad(300, 90, 320, 110)
	boxes[62] = quad(30, 62, 70, 78)                                    // inside Menu (53)
	boxes[60], boxes[65] = quad(0, 25, 200, 55), quad(0, 265, 200, 295) // over Covered (51) and Framed (64)
	boxes[76], boxes[82] = quad(0, 535, 200, 565), quad(0, 625, 200, 655)
	boxes[69], boxes[80] = quad(0, 900, 100, 920), quad(400, 0, 700, 300)
	for i, b := range []int64{89, 90, 91, 92, 96, 97, 98} {
		boxes[b] = quad(800, float64(30*i), 900, float64(30*i+20))
	}
	be.fc.doc(formURL, &fakeDoc{title: "Form", els: els, boxes: boxes, onTop: []int64{60, 61, 65, 76, 82}})
}

// rev reads a tab's revision from a snapshot.
func (be *benv) rev(tab string) int {
	be.t.Helper()
	m := regexp.MustCompile(`rev (\d+)`).FindStringSubmatch(be.snapshot(tab))
	if m == nil {
		be.t.Fatal("no revision in the snapshot")
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func (be *benv) ref(tab string, backend int64) string {
	be.t.Helper()
	return fmt.Sprintf("@%d:0:%d", be.rev(tab), backend)
}

func (be *benv) form() string {
	be.t.Helper()
	be.formDoc()
	return be.open(be.c, formURL).Tab
}

func wantErr(t *testing.T, what string, err error, kind error, text string) {
	t.Helper()
	if !errors.Is(err, kind) || !strings.Contains(err.Error(), text) {
		t.Fatalf("%s: %v, want %v with %q", what, err, kind, text)
	}
}

// TestBrowserActionEventsFirst is the regression test for an action
// whose answer reached the op before the driver had read the navigation
// events that came ahead of it, so a page change read as none.
func TestBrowserActionEventsFirst(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	be.fc.mu.Lock()
	be.fc.noise = 200
	be.fc.mu.Unlock()
	res, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 50)})
	if err != nil || !res.Changed || res.URL != nextURL {
		t.Fatalf("click %+v %v", res, err)
	}
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: formURL}); err != nil {
		t.Fatal(err)
	}
	res, err = be.b.Type(ctx, be.c, tab, Typing{Ref: be.ref(tab, 55), Text: "pat@example.com", Submit: true})
	if err != nil || !res.Changed || res.URL != nextURL {
		t.Fatalf("type and submit %+v %v", res, err)
	}
}

func TestBrowserClick(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	ref := be.ref(tab, 50)
	res, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref})
	if err != nil || !res.Changed || res.URL != nextURL || res.Target != `button "Buy"` || res.Dialog != "" {
		t.Fatalf("click %+v %v", res, err)
	}
	var kinds []string
	for _, p := range be.fc.callsOf("Input.dispatchMouseEvent") {
		kinds = append(kinds, fmt.Sprintf("%s %v,%v %v %v", p["type"], p["x"], p["y"], p["button"], p["clickCount"]))
	}
	if want := []string{"mouseMoved 50,10 <nil> <nil>", "mousePressed 50,10 left 1", "mouseReleased 50,10 left 1"}; !slices.Equal(kinds, want) {
		t.Fatalf("mouse %v", kinds)
	}
	if be.fc.calledN("Target.activateTarget") != 1 || be.fc.calledN("Runtime.releaseObjectGroup") != 1 {
		t.Fatal("the tab was not brought to the front, or its objects not released")
	}
	// The new page made the reference stale.
	_, err = be.b.Click(ctx, be.c, tab, Click{Ref: ref})
	wantErr(t, "stale", err, ErrStale, "take a new snapshot")

	// A double right click.
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: formURL}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 53), Button: "right", Count: 2}); err != nil {
		t.Fatal(err)
	}
	if p := be.fc.lastCall("Input.dispatchMouseEvent"); p["button"] != "right" || p["clickCount"] != 2.0 {
		t.Fatalf("double right click %v", p)
	}
	for _, c := range []Click{{Ref: ref, Button: "back"}, {Ref: ref, Count: 4}, {Ref: "nope"}} {
		if _, err := be.b.Click(ctx, be.c, tab, c); !errors.Is(err, ErrBrowserInput) {
			t.Fatalf("%+v: %v", c, err)
		}
	}
}

func TestBrowserActionability(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	ref := func(b int64) string { return fmt.Sprintf("@%d:0:%d", rev, b) }
	for _, c := range []struct {
		el   int64
		kind error
		text string
	}{
		{51, ErrNotActionable, "covered: " + ref(51) + " is covered by another element"},
		{64, ErrNotActionable, "covered"}, // by a frame
		{77, ErrNotActionable, "covered"}, // by a node out of reach
		{66, ErrNotActionable, "hidden: " + ref(66) + " is not shown"},
		{67, ErrNotActionable, "disabled"},
		{68, ErrNotActionable, "has no box"},
		{69, ErrNotActionable, "not in the viewport"},
		{70, ErrBrowserInput, "use browser_select"},
		{81, ErrStale, "no longer in the page"},
		{999, ErrStale, "no longer in the page"},
		{88, nil, "a check in the page answered"},
	} {
		_, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref(c.el)})
		if err == nil || (c.kind != nil && !errors.Is(err, c.kind)) || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%d: %v, want %v %q", c.el, err, c.kind, c.text)
		}
	}
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref(83)}); err == nil || !strings.Contains(err.Error(), "a check in the page failed: Uncaught TypeError") {
		t.Fatalf("a failing check: %v", err)
	}
	if got := be.fc.clicked(); len(got) != 0 {
		t.Fatalf("clicked %v", got)
	}
	// A label of the target, and a node inside it, count as the target.
	if res, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref(52)}); err != nil || res.Target != `checkbox "Agree"` {
		t.Fatalf("by its label: %+v %v", res, err)
	}
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref(53)}); err != nil {
		t.Fatalf("by a child: %v", err)
	}
	if got := be.fc.clicked(); !slices.Equal(got, []int64{61, 62}) {
		t.Fatalf("clicked %v", got)
	}
	// Failures of the browser.
	for method, want := range map[string]string{"DOM.getNodeForLocation": "covered", "DOM.getContentQuads": "has no box", "Page.getLayoutMetrics": "boom",
		"Accessibility.getPartialAXTree": "", "Page.createIsolatedWorld": "boom"} {
		be.fc.setFail(method, "boom")
		res, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref(53)})
		be.fc.setFail(method, "")
		switch {
		case want == "" && (err != nil || res.Target != ""):
			t.Errorf("%s: %+v %v", method, res, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v", method, err)
		}
	}
}

func TestBrowserType(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	ref := func(b int64) string { return fmt.Sprintf("@%d:0:%d", rev, b) }

	// Refused and unreachable fields get no focus and no text.
	for _, c := range []struct {
		el   int64
		kind error
		text string
	}{
		{56, ErrRefused, "is a password field"},
		{57, ErrRefused, "is a one-time code field"},
		{75, ErrNotActionable, "not_editable"},
		{66, ErrNotActionable, "hidden"},
		{79, ErrNotActionable, "not_focused"},
		{87, ErrNotActionable, "not_focused"},
		{81, ErrStale, "no longer"},
	} {
		_, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(c.el), Text: "hunter2"})
		wantErr(t, strconv.FormatInt(c.el, 10), err, c.kind, c.text)
	}
	if n := be.fc.calledN("Input.insertText"); n != 0 {
		t.Fatalf("typed %d times", n)
	}
	be.fc.setFail("DOM.focus", "boom")
	_, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(55), Text: "x"})
	wantErr(t, "no focus", err, ErrNotActionable, "cannot take the focus")
	be.fc.setFail("DOM.focus", "")
	if _, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(55), Text: strings.Repeat("x", maxTypeText+1)}); !errors.Is(err, ErrBrowserInput) {
		t.Fatalf("too long: %v", err)
	}

	// Empty text clears the field.
	if _, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(55)}); err != nil {
		t.Fatal(err)
	}
	if p := be.fc.lastCall("Input.dispatchKeyEvent"); p["key"] != "Backspace" || p["type"] != "keyUp" {
		t.Fatalf("clear %v", p)
	}
	// A date takes its value as a picker sets it; a value it rejects fails.
	if res, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(59), Text: "2026-03-31"}); err != nil || res.Changed || be.fc.elValue(formURL, 59) != "2026-03-31" {
		t.Fatalf("date %+v %v", res, err)
	}
	_, err = be.b.Type(ctx, be.c, tab, Typing{Ref: ref(78), Text: "11"})
	wantErr(t, "rejected", err, ErrBrowserInput, "did not take")

	// Typed text replaces the field's, and Enter submits it.
	res, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(55), Text: "pat@example.com", Submit: true})
	if err != nil || !res.Changed || res.URL != nextURL || res.Target != `textbox "Email"` || be.fc.elValue(formURL, 55) != "pat@example.com" {
		t.Fatalf("type %+v %v", res, err)
	}
	if be.fc.calledN("Input.insertText") != 1 || be.fc.lastCall("Input.insertText")["text"] != "pat@example.com" {
		t.Fatal("not typed")
	}
	downs := 0
	for _, p := range be.fc.callsOf("Input.dispatchKeyEvent") {
		if p["key"] == "Enter" && p["type"] == "keyDown" && p["text"] == "\r" {
			downs++
		}
	}
	if downs != 1 {
		t.Fatalf("Enter pressed %d times", downs)
	}
	// A date field submits too.
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: formURL}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.Type(ctx, be.c, tab, Typing{Ref: be.ref(tab, 59), Text: "2026-04-01", Submit: true}); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserSelectAndCheck(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	ref := func(b int64) string { return fmt.Sprintf("@%d:0:%d", rev, b) }

	res, err := be.b.Select(ctx, be.c, tab, ref(58), "portugal")
	if err != nil || res.Selected != "Portugal" || res.Target != `combobox "Country"` || be.fc.elValue(formURL, 58) != "pt" {
		t.Fatalf("select %+v %v", res, err)
	}
	for _, c := range []struct {
		el          int64
		option, err string
	}{{58, "Closed", "is disabled"}, {58, "Mars", "no option"}, {50, "x", "not a list box"}, {66, "x", "hidden"}, {81, "x", "no longer"}} {
		if _, err := be.b.Select(ctx, be.c, tab, ref(c.el), c.option); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("select %d %s: %v", c.el, c.option, err)
		}
	}
	if _, err := be.b.Select(ctx, be.c, tab, "bad", "x"); !errors.Is(err, ErrBrowserInput) {
		t.Fatal(err)
	}

	// A checkbox under its label is clicked once; a second check is a
	// no-op.
	for range 2 {
		res, err := be.b.Check(ctx, be.c, tab, ref(52), true)
		if err != nil || res.Checked == nil || !*res.Checked {
			t.Fatalf("check %+v %v", res, err)
		}
	}
	if got := be.fc.clicked(); !slices.Equal(got, []int64{61}) {
		t.Fatalf("clicked %v", got)
	}
	for _, c := range []struct {
		el   int64
		want bool
		kind error
		text string
	}{
		{71, false, ErrBrowserInput, "radio button"},
		{74, true, ErrNotActionable, "did not check"},
		{75, true, ErrBrowserInput, "not a checkbox"},
		{51, true, ErrBrowserInput, "not a checkbox"},
		{81, true, ErrStale, "no longer"},
	} {
		_, err := be.b.Check(ctx, be.c, tab, ref(c.el), c.want)
		wantErr(t, strconv.FormatInt(c.el, 10), err, c.kind, c.text)
	}
	be.fc.mu.Lock()
	be.fc.docs[formURL].els[51].facts["checked"] = false
	be.fc.mu.Unlock()
	_, err = be.b.Check(ctx, be.c, tab, ref(51), true)
	wantErr(t, "covered", err, ErrNotActionable, "covered")
	// A box that leaves the page, or loads another, is not read back.
	if res, err := be.b.Check(ctx, be.c, tab, ref(86), true); err != nil || res.Checked != nil {
		t.Fatalf("vanished %+v %v", res, err)
	}
	if res, err := be.b.Check(ctx, be.c, tab, ref(84), true); err != nil || !res.Changed || res.Checked != nil {
		t.Fatalf("navigated %+v %v", res, err)
	}
	if _, err := be.b.Check(ctx, be.c, tab, "bad", true); !errors.Is(err, ErrBrowserInput) {
		t.Fatal(err)
	}
}

func TestBrowserDialog(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	ref := func(b int64) string { return fmt.Sprintf("@%d:0:%d", rev, b) }

	_, err := be.b.Dialog(ctx, be.c, tab, DialogAnswer{Accept: true})
	wantErr(t, "no dialog", err, ErrBrowserInput, "no dialog is open")
	for _, a := range []DialogAnswer{{}, {Accept: true, Dismiss: true}, {Dismiss: true, Text: "x"}} {
		if _, err := be.b.Dialog(ctx, be.c, tab, a); !errors.Is(err, ErrBrowserInput) {
			t.Fatalf("%+v: %v", a, err)
		}
	}

	// A click that opens a dialog reports it, and the page takes nothing
	// else until it is answered.
	res, err := be.b.Click(ctx, be.c, tab, Click{Ref: ref(54)})
	if err != nil || res.Dialog != `alert "Sure?"` || res.Changed {
		t.Fatalf("alert %+v %v", res, err)
	}
	_, err = be.b.Click(ctx, be.c, tab, Click{Ref: ref(50)})
	wantErr(t, "while open", err, ErrBrowserInput, "answer it with browser_dialog")
	if s := be.snapshot(tab); !strings.Contains(s, `dialog: alert "Sure?"`) || !strings.Contains(s, "waits for the dialog") {
		t.Fatalf("snapshot %s", s)
	}
	if v, err := be.b.SnapshotImage(ctx, be.c, tab, true); err != nil || v.Image != nil || v.NoImage != "the page waits for a dialog" {
		t.Fatalf("an image while a dialog is open %+v %v", v, err)
	}
	if _, err := be.b.Dialog(ctx, be.c, tab, DialogAnswer{Accept: true, Text: "yes"}); err != nil {
		t.Fatal(err)
	}
	if p := be.fc.lastCall("Page.handleJavaScriptDialog"); p["accept"] != true || p["promptText"] != "yes" {
		t.Fatalf("answer %v", p)
	}
	eventually(t, "the dialog to close", func() bool { return !strings.Contains(be.snapshot(tab), "Sure?") })

	// A checkbox that asks is not read back.
	if res, err := be.b.Check(ctx, be.c, tab, be.ref(tab, 85), true); err != nil || res.Dialog == "" || res.Checked != nil {
		t.Fatalf("asked %+v %v", res, err)
	}
	if _, err := be.b.Dialog(ctx, be.c, tab, DialogAnswer{Dismiss: true}); err != nil {
		t.Fatal(err)
	}
	// An answer the browser refuses while a dialog shows is reported as
	// it is.
	be.fc.emit("Page.javascriptDialogOpening", "S2", map[string]any{"type": "confirm", "message": "Again?"})
	eventually(t, "a new dialog", func() bool { return strings.Contains(be.snapshot(tab), "Again?") })
	if _, err := be.b.Dialog(ctx, be.c, tab, DialogAnswer{Dismiss: true}); err == nil || errors.Is(err, ErrBrowserInput) {
		t.Fatalf("refused answer: %v", err)
	}
}

func TestBrowserPressScrollHover(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	ref := func(b int64) string { return fmt.Sprintf("@%d:0:%d", rev, b) }

	if _, err := be.b.Hover(ctx, be.c, tab, ref(53)); err != nil {
		t.Fatal(err)
	}
	if p := be.fc.lastCall("Input.dispatchMouseEvent"); p["type"] != "mouseMoved" || len(be.fc.clicked()) != 0 {
		t.Fatalf("hover %v", p)
	}
	_, err := be.b.Hover(ctx, be.c, tab, ref(51))
	wantErr(t, "hover covered", err, ErrNotActionable, "covered")
	if _, err := be.b.Hover(ctx, be.c, tab, "x"); !errors.Is(err, ErrBrowserInput) {
		t.Fatal(err)
	}
	_, err = be.b.Hover(ctx, be.c, tab, ref(81))
	wantErr(t, "hover gone", err, ErrStale, "no longer")

	// Scrolling: the page by most of the viewport, an element into view,
	// and an element's own content.
	for dir, want := range map[string][2]float64{"down": {0, 640}, "up": {0, -640}, "right": {1024, 0}, "left": {-1024, 0}} {
		if _, err := be.b.Scroll(ctx, be.c, tab, Scroll{Direction: dir}); err != nil {
			t.Fatal(err)
		}
		if p := be.fc.lastCall("Input.dispatchMouseEvent"); p["type"] != "mouseWheel" || p["x"] != 640.0 || p["y"] != 400.0 ||
			p["deltaX"] != want[0] || p["deltaY"] != want[1] {
			t.Fatalf("%s: %v", dir, p)
		}
	}
	scrolls := be.fc.calledN("DOM.scrollIntoViewIfNeeded")
	if res, err := be.b.Scroll(ctx, be.c, tab, Scroll{Ref: ref(69)}); err != nil || res.Target != `button "Far"` ||
		be.fc.calledN("DOM.scrollIntoViewIfNeeded") != scrolls+1 {
		t.Fatalf("into view %+v %v", res, err)
	}
	if _, err := be.b.Scroll(ctx, be.c, tab, Scroll{Ref: ref(80), Direction: "down"}); err != nil {
		t.Fatal(err)
	}
	if p := be.fc.lastCall("Input.dispatchMouseEvent"); p["x"] != 550.0 || p["y"] != 150.0 {
		t.Fatalf("in an element %v", p)
	}
	for _, c := range []struct {
		s    Scroll
		kind error
		text string
	}{
		{Scroll{}, ErrBrowserInput, "give a ref"},
		{Scroll{Direction: "sideways"}, ErrBrowserInput, "direction"},
		{Scroll{Ref: "x"}, ErrBrowserInput, "reference"},
		{Scroll{Ref: ref(66)}, ErrNotActionable, "hidden"},
		{Scroll{Ref: ref(51), Direction: "down"}, ErrNotActionable, "covered"},
		{Scroll{Ref: ref(81), Direction: "down"}, ErrStale, "no longer"},
	} {
		_, err := be.b.Scroll(ctx, be.c, tab, c.s)
		wantErr(t, fmt.Sprintf("%+v", c.s), err, c.kind, c.text)
	}
	be.fc.setFail("Page.getLayoutMetrics", "boom")
	if _, err := be.b.Scroll(ctx, be.c, tab, Scroll{Direction: "down"}); err == nil {
		t.Fatal("no viewport")
	}
	be.fc.setFail("Page.getLayoutMetrics", "")

	// Keys go to the focused element: Enter submits the email field.
	if _, err := be.b.Type(ctx, be.c, tab, Typing{Ref: ref(55), Text: "pat"}); err != nil {
		t.Fatal(err)
	}
	if res, err := be.b.Press(ctx, be.c, tab, "Control+a"); err != nil || res.Changed {
		t.Fatalf("select all %+v %v", res, err)
	}
	if p := be.fc.lastCall("Input.dispatchKeyEvent"); p["key"] != "a" || p["code"] != "KeyA" || p["modifiers"] != 2.0 || p["text"] != nil {
		t.Fatalf("chord %v", p)
	}
	if res, err := be.b.Press(ctx, be.c, tab, "Enter"); err != nil || !res.Changed || res.URL != nextURL {
		t.Fatalf("enter %+v %v", res, err)
	}
	if _, err := be.b.Press(ctx, be.c, tab, "q"); !errors.Is(err, ErrBrowserInput) {
		t.Fatal(err)
	}
	be.fc.setFail("Input.dispatchKeyEvent", "boom")
	if _, err := be.b.Press(ctx, be.c, tab, "Tab"); err == nil {
		t.Fatal("a failed key")
	}
	be.fc.setFail("Input.dispatchKeyEvent", "")
	be.fc.setFail("Target.activateTarget", "boom")
	if _, err := be.b.Press(ctx, be.c, tab, "Tab"); err == nil {
		t.Fatal("not brought to the front")
	}
}

func TestParseKey(t *testing.T) {
	for in, want := range map[string]keyDef{
		"Enter":            {key: "Enter", code: "Enter", vk: 13, text: "\r"},
		" escape ":         {key: "Escape", code: "Escape", vk: 27},
		"Space":            {key: " ", code: "Space", vk: 32, text: " "},
		"Shift+Tab":        {key: "Tab", code: "Tab", vk: 9, mods: modShift},
		"Shift+Enter":      {key: "Enter", code: "Enter", vk: 13, text: "\r", mods: modShift},
		"Control+Enter":    {key: "Enter", code: "Enter", vk: 13, mods: modCtrl},
		"Ctrl+A":           {key: "a", code: "KeyA", vk: 65, mods: modCtrl},
		"Control+Shift+z":  {key: "Z", code: "KeyZ", vk: 90, mods: modCtrl | modShift},
		"Alt+1":            {key: "1", code: "Digit1", vk: 49, mods: modAlt},
		"Meta+ArrowLeft":   {key: "ArrowLeft", code: "ArrowLeft", vk: 37, mods: modMeta},
		"control+pagedown": {key: "PageDown", code: "PageDown", vk: 34, mods: modCtrl},
	} {
		got, err := parseKey(in)
		if err != nil || got != want {
			t.Errorf("parseKey(%q) = %+v %v, want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "a", "Shift+a", "F5", "Hyper+a", "Control+Control+a", "Control+", "Control+@", "Control+é", "Control+V", "Meta+v"} {
		if _, err := parseKey(in); !errors.Is(err, ErrBrowserInput) {
			t.Errorf("parseKey(%q): %v", in, err)
		}
	}
	if _, err := parseKey("Control+v"); err == nil || !strings.Contains(err.Error(), "does not paste") {
		t.Fatalf("paste: %v", err)
	}
}

func TestBrowserLoads(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	// A load that stops without a new document, as a download, changes
	// nothing.
	if res, err := be.b.Click(ctx, be.c, tab, Click{Ref: fmt.Sprintf("@%d:0:72", rev)}); err != nil || res.Changed {
		t.Fatalf("download %+v %v", res, err)
	}
	// A load that commits after the page settled is waited for.
	if res, err := be.b.Click(ctx, be.c, tab, Click{Ref: fmt.Sprintf("@%d:0:73", rev)}); err != nil || !res.Changed || res.URL != nextURL {
		t.Fatalf("slow %+v %v", res, err)
	}
	if be.rev(tab) == rev {
		t.Fatal("the revision did not move")
	}
}

func TestBrowserSteps(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.form()
	rev := be.rev(tab)
	ref := func(b int64) string { return fmt.Sprintf("@%d:0:%d", rev, b) }
	text := func(s string) *string { return &s }
	yes := true

	var seen []StepOutcome
	collect := func(o StepOutcome) { seen = append(seen, o) }
	out, url, err := be.b.Steps(ctx, be.c, tab, []Step{
		{Action: "type", Ref: ref(55), Text: text("pat")},
		{Action: "check", Ref: ref(52), Checked: &yes},
		{Action: "select", Ref: ref(58), Option: "Brazil"},
		{Action: "hover", Ref: ref(53)},
		{Action: "scroll", Direction: "down"},
		{Action: "press", Key: "Tab"},
		{Action: "click", Ref: ref(50)},
		{Action: "click", Ref: ref(51)},
		{Action: "click", Ref: ref(53)},
	}, collect)
	if err != nil || url != nextURL {
		t.Fatalf("steps %v %s", err, url)
	}
	for _, want := range []string{
		"step 1 type " + ref(55) + ` textbox "Email": ok` + "\n",
		"step 2 check " + ref(52) + ` checkbox "Agree": ok, checked` + "\n",
		"step 3 select " + ref(58) + ` combobox "Country": ok, selected "Brazil"` + "\n",
		"step 5 scroll down: ok\n",
		"step 6 press Tab: ok\n",
		"step 7 click " + ref(50) + ` button "Buy": ok, new page ` + nextURL + "\n",
		"step 8 click " + ref(51) + ": failed: stale reference",
		"(1 steps not run)\n\npage " + nextURL,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in\n%s", want, out)
		}
	}
	if len(seen) != 8 || seen[7].Err == nil || seen[6].URL != nextURL || seen[0].Step.tool() != ToolBrowserType {
		t.Fatalf("outcomes %+v", seen)
	}

	// A wait step, a dialog that stops the batch, and a page with nothing
	// to show at the end.
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{URL: formURL}); err != nil {
		t.Fatal(err)
	}
	rev = be.rev(tab)
	out, _, err = be.b.Steps(ctx, be.c, tab, []Step{
		{Action: "wait", URL: "/form", Timeout: 1},
		{Action: "click", Ref: ref(54)},
		{Action: "click", Ref: ref(50)},
	}, func(StepOutcome) {})
	if err != nil || !strings.Contains(out, "step 1 wait: ok\n") || !strings.Contains(out, `step 2 click `+ref(54)+` button "Delete": ok, dialog alert "Sure?"`) ||
		!strings.Contains(out, "step 3 click "+ref(50)+": failed: invalid input: a JavaScript dialog is open") || !strings.Contains(out, "waits for the dialog") {
		t.Fatalf("dialog batch %v\n%s", err, out)
	}
	if _, err := be.b.Dialog(ctx, be.c, tab, DialogAnswer{Accept: true}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the dialog to close", func() bool { return !strings.Contains(be.snapshot(tab), "Sure?") })
	be.fc.setFail("Page.getFrameTree", "boom")
	out, _, err = be.b.Steps(ctx, be.c, tab, []Step{{Action: "press", Key: "Escape"}}, func(StepOutcome) {})
	be.fc.setFail("Page.getFrameTree", "")
	if err != nil || !strings.Contains(out, "step 1 press Escape: ok\n\n(no snapshot: cdp: boom") {
		t.Fatalf("no snapshot %v\n%s", err, out)
	}

	// A person who takes control stops the batch before its next step.
	c, _ := be.m.Get(ctx, be.owner)
	var tk *store.TakeoverRow
	out, _, err = be.b.Steps(ctx, be.c, tab, []Step{{Action: "press", Key: "Tab"}, {Action: "press", Key: "Tab"}}, func(o StepOutcome) {
		if o.N == 1 {
			var err error
			if tk, err = be.st.TakeControl(ctx, c.ID, "pat", be.clk.now()); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil || !strings.Contains(out, "step 2 press Tab: failed: held: person_has_control") || !strings.Contains(out, "(no snapshot: held") {
		t.Fatalf("held %v\n%s", err, out)
	}
	if _, err := be.st.EndTakeover(ctx, tk.ID, store.TakeoverReturned, be.clk.now(), store.TakeoverActive); err != nil {
		t.Fatal(err)
	}

	// The call's time covers the whole batch.
	be.b.o.CallTimeout = 300 * time.Millisecond
	_, _, err = be.b.Steps(ctx, be.c, tab, []Step{{Action: "wait", Text: text("never there"), Timeout: 5}}, func(StepOutcome) {})
	wantErr(t, "timed out", err, ErrUncertain, "did not finish")
	be.b.o.CallTimeout = 5 * time.Second
	if _, _, err := be.b.Steps(ctx, be.c, "tab_nope", []Step{{Action: "press", Key: "Tab"}}, func(StepOutcome) {}); !errors.Is(err, ErrNoTab) {
		t.Fatal(err)
	}
}

func TestCheckSteps(t *testing.T) {
	text := func(s string) *string { return &s }
	yes := true
	ok := []Step{
		{Action: "click", Ref: "@1:0:5", Button: "middle", Count: 2},
		{Action: "type", Ref: "@1:0:5", Text: text(""), Submit: true},
		{Action: "select", Ref: "@1:0:5", Option: "a"},
		{Action: "check", Ref: "@1:0:5", Checked: &yes},
		{Action: "press", Key: "Enter"},
		{Action: "scroll", Ref: "@1:0:5"},
		{Action: "hover", Ref: "@1:0:5"},
		{Action: "wait", URL: "/done", Timeout: 30},
	}
	if err := checkSteps(ok); err != nil {
		t.Fatal(err)
	}
	for want, steps := range map[string][]Step{
		"give 1 to 20 steps":                  nil,
		"step 1: action is one of click":      {{Action: "jump"}},
		"step 1: click needs ref":             {{Action: "click"}},
		"step 1: type needs text":             {{Action: "type", Ref: "@1:0:5"}},
		"step 1: press takes key, not ref":    {{Action: "press", Key: "Tab", Ref: "@1:0:5"}},
		"step 1: wait takes text, ref, url":   {{Action: "wait", Option: "x"}},
		"step 2: count is 1, 2 or 3":          {ok[0], {Action: "click", Ref: "@1:0:5", Count: 9}},
		"step 1: reference \"x\"":             {{Action: "hover", Ref: "x"}},
		"step 1: \"q\" is not a key":          {{Action: "press", Key: "q"}},
		"step 1: direction is up":             {{Action: "scroll", Direction: "in"}},
		"step 1: give exactly one of text":    {{Action: "wait", URL: "a", Ref: "@1:0:5"}},
		"step 1: the timeout must be between": {{Action: "wait", URL: "a", Timeout: 31}},
		"step 1: text is longer":              {{Action: "type", Ref: "@1:0:5", Text: text(strings.Repeat("x", maxTypeText+1))}},
		"give 1 to 20 steps ":                 slices.Repeat([]Step{ok[4]}, maxSteps+1),
	} {
		err := checkSteps(steps)
		if !errors.Is(err, ErrBrowserInput) || !strings.Contains(err.Error(), strings.TrimSpace(want)) {
			t.Errorf("%q: %v", want, err)
		}
	}
}
