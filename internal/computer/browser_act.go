package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"icaro/internal/computer/cdp"
)

// Acting tool errors (ADR 0054).
var (
	// ErrNotActionable is an element an action cannot reach. The message
	// starts with the reason: hidden, disabled, covered, not_editable or
	// not_focused.
	ErrNotActionable = errors.New("not actionable")
	// ErrRefused is a field the agent never types into: a password, a
	// one-time code or a payment card. Secrets go through sign_in, or
	// through a person who takes over.
	ErrRefused = errors.New("refused")
)

const (
	// maxTypeText bounds what one browser_type sends.
	maxTypeText = 10000
	// objectGroup holds the objects an op resolves in an isolated world,
	// released when it ends.
	objectGroup = "icaro"
	// scrollShare is how much of the viewport a scroll moves.
	scrollShare = 0.8
	// releaseWait bounds freeing an op's objects.
	releaseWait = 2 * time.Second
)

// inspectScript reads, in an isolated world, what the checks need of an
// element. A text node stands for its parent element.
const inspectScript = `function() {
  const el = this.nodeType === 1 ? this : this.parentElement;
  if (!el || !el.isConnected) return {connected: false};
  const input = el.localName === 'input';
  const type = input ? el.type : '';
  const attrs = input ? ['type', type] : [];
  for (const n of ['autocomplete', 'name', 'id', 'inputmode', 'maxlength', 'placeholder', 'aria-label']) {
    const v = el.getAttribute(n);
    if (v !== null) attrs.push(n, v.slice(0, 200));
  }
  const noText = ['button', 'checkbox', 'radio', 'submit', 'reset', 'image', 'file', 'hidden'];
  let checked = null;
  if (type === 'checkbox' || type === 'radio') checked = el.checked;
  else if (el.hasAttribute('aria-checked')) checked = el.getAttribute('aria-checked') === 'true';
  return {
    connected: true,
    tag: el.localName,
    type: type,
    visible: el.getClientRects().length > 0 && (!el.checkVisibility || el.checkVisibility({visibilityProperty: true})),
    disabled: el.matches(':disabled') || el.getAttribute('aria-disabled') === 'true',
    multiple: input && el.multiple,
    editable: el.isContentEditable || (el.localName === 'textarea' && !el.readOnly) || (input && !el.readOnly && !noText.includes(type)),
    checked: checked,
    attrs: attrs,
  };
}`

// hitScript tells whether a hit test's node is the element, a node
// inside it (across shadow roots), or inside a label of it.
const hitScript = `function(hit) {
  const el = this.nodeType === 1 ? this : this.parentElement;
  for (let n = hit; n; n = n.parentNode || (n.nodeType === 11 ? n.host : null)) {
    if (n === el) return true;
    if (n.nodeType === 1 && n.localName === 'label' && n.control === el) return true;
  }
  return false;
}`

// focusScript finds the focused element from the top document, through
// frames and shadow roots.
const focusScript = `function() {
  let el = document.activeElement;
  for (let i = 0; el && i < 64; i++) {
    if (el.shadowRoot && el.shadowRoot.activeElement) { el = el.shadowRoot.activeElement; continue; }
    let doc = null;
    if (el.localName === 'iframe' || el.localName === 'frame') { try { doc = el.contentDocument; } catch (e) {} }
    if (doc && doc.activeElement) { el = doc.activeElement; continue; }
    break;
  }
  return el;
}`

// selectAllScript selects a field's text, so what is typed replaces it.
const selectAllScript = `function() {
  if (this.isContentEditable) {
    const range = this.ownerDocument.createRange();
    range.selectNodeContents(this);
    const sel = this.ownerDocument.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  } else if (typeof this.select === 'function') {
    this.select();
  }
}`

// setValueScript sets a date, time, color or range field, which take no
// typed text, as a person's picker does.
const setValueScript = `function(v) {
  this.focus();
  this.value = v;
  if (this.value !== v) return false;
  this.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
  this.dispatchEvent(new Event('change', {bubbles: true}));
  return true;
}`

// selectScript picks an option of a select element by value or label.
const selectScript = `function(want) {
  const norm = s => s.replace(/\s+/g, ' ').trim().toLowerCase();
  const opts = Array.from(this.options);
  const o = opts.find(o => o.value === want) || opts.find(o => norm(o.label) === norm(want));
  if (!o) return {ok: false, reason: 'missing'};
  if (o.disabled) return {ok: false, reason: 'disabled'};
  for (const p of opts) p.selected = p === o;
  this.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
  this.dispatchEvent(new Event('change', {bubbles: true}));
  return {ok: true, label: o.label};
}`

// valueTypes are the input types set by value rather than typed into.
var valueTypes = map[string]bool{"date": true, "time": true, "datetime-local": true, "month": true, "week": true, "color": true, "range": true}

// facts are what inspectScript reads of an element.
type facts struct {
	Connected bool     `json:"connected"`
	Tag       string   `json:"tag"`
	Type      string   `json:"type"`
	Visible   bool     `json:"visible"`
	Disabled  bool     `json:"disabled"`
	Multiple  bool     `json:"multiple"`
	Editable  bool     `json:"editable"`
	Checked   *bool    `json:"checked"`
	Attrs     []string `json:"attrs"`
}

// elem is an element an action resolved from a reference.
type elem struct {
	ref     string
	backend int64
	frame   string // its frame's id
	world   int64  // the isolated world of its frame
	object  string // the element in that world
	facts   facts
	label   string // its role and name, for the result and the log
}

func gone(ref string) error {
	return fmt.Errorf("%w: %s is no longer in the page; take a new snapshot", ErrStale, ref)
}

func notActionable(reason string, e *elem, detail string) error {
	return fmt.Errorf("%w: %s: %s %s", ErrNotActionable, reason, e.ref, detail)
}

// worldIn creates (or finds) the daemon's isolated world in a frame.
func (x *opEnv) worldIn(ctx context.Context, frame string) (int64, error) {
	var r struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	err := x.c.Call(ctx, x.tab.Session, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": "icaro"}, &r)
	return r.ExecutionContextID, err
}

// object resolves a node in an isolated world.
func (x *opEnv) object(ctx context.Context, backend, world int64) (string, error) {
	var r struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	err := x.c.Call(ctx, x.tab.Session, "DOM.resolveNode", map[string]any{"backendNodeId": backend, "executionContextId": world, "objectGroup": objectGroup}, &r)
	return r.Object.ObjectID, err
}

// callOn runs fn on an object of an isolated world and reads the value it
// returns into out.
func (x *opEnv) callOn(ctx context.Context, object, fn string, out any, args ...map[string]any) error {
	params := map[string]any{"objectId": object, "functionDeclaration": fn, "returnByValue": true}
	if len(args) > 0 {
		params["arguments"] = args
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Runtime.callFunctionOn", params, &r); err != nil {
		return err
	}
	if r.Exception != nil {
		return fmt.Errorf("a check in the page failed: %s", oneLine(r.Exception.Text))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(r.Result.Value, out); err != nil {
		return fmt.Errorf("a check in the page answered %s: %w", oneLine(string(r.Result.Value)), err)
	}
	return nil
}

// locate resolves a reference to an element in its frame's isolated
// world and reads what the checks need.
func (x *opEnv) locate(ctx context.Context, ref string) (*elem, error) {
	backend, frame, err := x.resolveRef(ref)
	if err != nil {
		return nil, err
	}
	e := &elem{ref: ref, backend: backend, frame: frame}
	if e.world, err = x.worldIn(ctx, frame); err != nil {
		return nil, err
	}
	if e.object, err = x.object(ctx, backend, e.world); err != nil {
		return nil, gone(ref)
	}
	if err := x.callOn(ctx, e.object, inspectScript, &e.facts); err != nil {
		return nil, err
	}
	if !e.facts.Connected {
		return nil, gone(ref)
	}
	e.label = x.label(ctx, backend)
	return e, nil
}

// label is an element's role and accessible name.
func (x *opEnv) label(ctx context.Context, backend int64) string {
	var r struct {
		Nodes []axNode `json:"nodes"`
	}
	if x.c.Call(ctx, x.tab.Session, "Accessibility.getPartialAXTree", map[string]any{"backendNodeId": backend, "fetchRelatives": false}, &r) != nil || len(r.Nodes) == 0 {
		return ""
	}
	n := r.Nodes[0]
	for _, m := range r.Nodes {
		if m.BackendID == backend {
			n = m
		}
	}
	role, name := n.Role.text(), oneLine(n.Name.text())
	if r := []rune(name); len(r) > 80 {
		name = string(r[:80]) + "…"
	}
	if name == "" {
		return role
	}
	return role + " " + strconv.Quote(name)
}

// usable checks an element is shown and enabled.
func usable(e *elem) error {
	switch {
	case e.facts.Tag == "option":
		return fmt.Errorf("%w: %s is an option of a list; use browser_select on the list", ErrBrowserInput, e.ref)
	case !e.facts.Visible:
		return notActionable("hidden", e, "is not shown on the page")
	case e.facts.Disabled:
		return notActionable("disabled", e, "is disabled")
	}
	return nil
}

// intoView scrolls an element into view.
func (x *opEnv) intoView(ctx context.Context, e *elem) error {
	if err := x.c.Call(ctx, x.tab.Session, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": e.backend}, nil); err != nil {
		// The node resolved, so it is there, but not laid out.
		return notActionable("hidden", e, "has no box on the page")
	}
	return nil
}

// viewport is the layout viewport's size.
func (x *opEnv) viewport(ctx context.Context) (w, h float64, err error) {
	var m struct {
		CSSLayoutViewport struct {
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
		} `json:"cssLayoutViewport"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Page.getLayoutMetrics", nil, &m); err != nil {
		return 0, 0, err
	}
	return m.CSSLayoutViewport.ClientWidth, m.CSSLayoutViewport.ClientHeight, nil
}

// point checks that a pointer action would reach an element (ADR 0054)
// and returns where to send it: the element is shown and enabled, it is
// scrolled into view, and a hit test at the centre of its first box in
// the viewport returns it, a node inside it or a label of it. Anything
// else there, such as an overlay or a frame, fails as covered.
func (x *opEnv) point(ctx context.Context, e *elem) (px, py float64, err error) {
	if err := usable(e); err != nil {
		return 0, 0, err
	}
	if err := x.intoView(ctx, e); err != nil {
		return 0, 0, err
	}
	var q struct {
		Quads [][]float64 `json:"quads"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "DOM.getContentQuads", map[string]any{"backendNodeId": e.backend}, &q); err != nil {
		return 0, 0, notActionable("hidden", e, "has no box on the page")
	}
	w, h, err := x.viewport(ctx)
	if err != nil {
		return 0, 0, err
	}
	found := false
	for _, quad := range q.Quads {
		if len(quad) != 8 {
			continue
		}
		b := box{x0: math.Inf(1), y0: math.Inf(1), x1: math.Inf(-1), y1: math.Inf(-1)}
		for i := 0; i < 8; i += 2 {
			b.x0, b.x1 = math.Min(b.x0, quad[i]), math.Max(b.x1, quad[i])
			b.y0, b.y1 = math.Min(b.y0, quad[i+1]), math.Max(b.y1, quad[i+1])
		}
		b = box{x0: math.Max(b.x0, 0), y0: math.Max(b.y0, 0), x1: math.Min(b.x1, w), y1: math.Min(b.y1, h)}
		if b.x1-b.x0 >= 1 && b.y1-b.y0 >= 1 {
			px, py, found = math.Floor((b.x0+b.x1)/2), math.Floor((b.y0+b.y1)/2), true
			break
		}
	}
	if !found {
		return 0, 0, notActionable("hidden", e, "is not in the viewport")
	}
	var hit struct {
		BackendNodeID int64  `json:"backendNodeId"`
		FrameID       string `json:"frameId"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "DOM.getNodeForLocation", map[string]any{"x": int(px), "y": int(py), "includeUserAgentShadowDOM": false}, &hit); err != nil {
		return 0, 0, notActionable("covered", e, "is not what is at its centre; take a new snapshot")
	}
	if hit.BackendNodeID == e.backend {
		return px, py, nil
	}
	inside := false
	if hit.FrameID == e.frame {
		if obj, err := x.object(ctx, hit.BackendNodeID, e.world); err == nil {
			if err := x.callOn(ctx, e.object, hitScript, &inside, map[string]any{"objectId": obj}); err != nil {
				return 0, 0, err
			}
		}
	}
	if !inside {
		return 0, 0, notActionable("covered", e, "is covered by another element at its centre; "+
			"close or move what covers it (a dialog, a banner or a menu), then take a new snapshot")
	}
	return px, py, nil
}

// mouse sends one mouse event; button is "" for a move.
func (x *opEnv) mouse(ctx context.Context, typ string, px, py float64, button string, count int) error {
	p := map[string]any{"type": typ, "x": px, "y": py}
	if button != "" {
		p["button"], p["clickCount"] = button, count
	}
	return x.c.Call(ctx, x.tab.Session, "Input.dispatchMouseEvent", p, nil)
}

// click moves to a point and presses a button there count times.
func (x *opEnv) click(ctx context.Context, px, py float64, button string, count int) error {
	if err := x.mouse(ctx, "mouseMoved", px, py, "", 0); err != nil {
		return err
	}
	for i := 1; i <= count; i++ {
		if err := x.mouse(ctx, "mousePressed", px, py, button, i); err != nil {
			return err
		}
		if err := x.mouse(ctx, "mouseReleased", px, py, button, i); err != nil {
			return err
		}
	}
	return nil
}

// effects are the events an action may cause, watched from before it.
type effects struct {
	dialog, newDoc, loading, stopped <-chan cdp.Event
}

func topFrame(method, frame string) func(cdp.Event) bool {
	return func(ev cdp.Event) bool {
		var p struct {
			FrameID string `json:"frameId"`
		}
		return ev.Method == method && json.Unmarshal(ev.Params, &p) == nil && p.FrameID == frame
	}
}

func isNewDocument(ev cdp.Event) bool { return ev.Method == "Page.frameNavigated" && isNavigation(ev) }

func isDialog(ev cdp.Event) bool { return ev.Method == "Page.javascriptDialogOpening" }

// dialogLine is how a snapshot and a result show a JavaScript dialog; it
// is "" for an event it cannot read.
func dialogLine(params json.RawMessage) string {
	var p struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(params, &p) != nil || p.Type == "" {
		return ""
	}
	return fmt.Sprintf("%s %q", p.Type, oneLine(p.Message))
}

// watch starts watching for an action's effects. The tab's target id is
// its top frame's id.
func (x *opEnv) watch(ctx context.Context) effects {
	s, top := x.tab.Session, x.tab.Target
	return effects{
		dialog:  x.expect(ctx, s, isDialog),
		newDoc:  x.expect(ctx, s, isNewDocument),
		loading: x.expect(ctx, s, topFrame("Page.frameStartedLoading", top)),
		stopped: x.expect(ctx, s, topFrame("Page.frameStoppedLoading", top)),
	}
}

// untilDialog runs f until it returns or a dialog opens, which it
// reports: an open dialog holds the page's answers to f until a
// browser_dialog closes it.
func untilDialog(ctx context.Context, dialog <-chan cdp.Event, f func(context.Context) error) (*cdp.Event, error) {
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- f(fctx) }()
	select {
	case err := <-errc:
		return nil, err
	case ev := <-dialog:
		cancel()
		<-errc //nolint:errcheck // f was cancelled, and its error says only that
		return &ev, nil
	}
}

// navigated reports whether a new document loaded: one committed
// already, or, when wait is set, one that started loading and commits
// before the load stops or navTimeout ends.
func (fx effects) navigated(ctx context.Context, wait bool) bool {
	select {
	case <-fx.newDoc:
		return true
	default:
	}
	if !wait {
		return false
	}
	select {
	case <-fx.loading:
	default:
		return false
	}
	t := time.NewTimer(navTimeout)
	defer t.Stop()
	select {
	case <-fx.newDoc:
		return true
	case <-fx.stopped:
		select {
		case <-fx.newDoc:
			return true
		default:
		}
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// act sends an input and waits for its effects (ADR 0054): a dialog it
// opens, a navigation it starts, and the page settling. It reports the
// page after them.
func (x *opEnv) act(ctx context.Context, e *elem, input func(context.Context) error) (*ActionResult, error) {
	began, choosers := x.tab.Began, x.tab.Choosers
	fx := x.watch(ctx)
	opened, err := untilDialog(ctx, fx.dialog, input)
	if err != nil {
		return nil, err
	}
	settle := func(max time.Duration) func(context.Context) error {
		return func(ctx context.Context) error { x.settle(ctx, max); return nil }
	}
	if opened == nil {
		opened, _ = untilDialog(ctx, fx.dialog, settle(settleAction))
	}
	// Events that came ahead of the answers above reach their waits.
	x.refresh(ctx)
	if opened == nil {
		select {
		case ev := <-fx.dialog:
			opened = &ev
		default:
		}
	}
	changed := fx.navigated(ctx, opened == nil)
	if changed && opened == nil {
		opened, _ = untilDialog(ctx, fx.dialog, settle(settleNav))
	}
	// A download may begin as the load ends.
	x.refresh(ctx)
	res := x.result(ctx, changed, "")
	if n := x.tab.Began - began; n > 0 {
		res.Downloads = x.tab.Recent[max(0, len(x.tab.Recent)-n):]
	}
	if x.tab.Choosers > choosers {
		res.FileChooser = x.tab.Chooser.line()
	}
	if opened != nil {
		res.Dialog = dialogLine(opened.Params)
	}
	if e != nil {
		res.Target = e.label
	}
	return res, nil
}

// ready prepares a tab for an action: attached, in front, so a person
// watching sees it and the page runs as a focused one, and with no dialog
// open, which would hold the page's answers.
func (x *opEnv) ready(ctx context.Context, dialogOK bool) error {
	if err := x.session(ctx); err != nil {
		return err
	}
	if x.tab.Dialog != "" && !dialogOK {
		return fmt.Errorf("%w: a JavaScript dialog is open on tab %s; answer it with browser_dialog first", ErrBrowserInput, x.tab.ID)
	}
	return x.c.Call(ctx, "", "Target.activateTarget", map[string]any{"targetId": x.tab.Target}, nil)
}

// release frees the objects the op resolved. It is best effort, and
// skipped while a dialog is open: the page answers nothing until then,
// and the objects go with the document anyway.
func (x *opEnv) release(ctx context.Context) {
	x.refresh(ctx)
	if x.tab.Session == "" || x.tab.Dialog != "" || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, releaseWait)
	defer cancel()
	_ = x.c.Call(ctx, x.tab.Session, "Runtime.releaseObjectGroup", map[string]any{"objectGroup": objectGroup}, nil)
}

// opAction runs an acting tool on a tab.
func opAction(dialogOK bool, do func(context.Context, *opEnv) (*ActionResult, error)) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.ready(ctx, dialogOK); err != nil {
			return nil, err
		}
		defer x.release(ctx)
		res, err := do(ctx, x)
		if err != nil {
			return nil, err
		}
		return res, nil
	}
}

// Click is browser_click's arguments.
type Click struct {
	Ref string
	// Button is left (the default), right or middle.
	Button string
	// Count is 1 (the default), 2 for a double click, or 3.
	Count int
}

func (c Click) normal() (Click, error) {
	if c.Button == "" {
		c.Button = "left"
	}
	if c.Count == 0 {
		c.Count = 1
	}
	if c.Button != "left" && c.Button != "right" && c.Button != "middle" {
		return c, fmt.Errorf("%w: button is left, right or middle", ErrBrowserInput)
	}
	if c.Count < 1 || c.Count > 3 {
		return c, fmt.Errorf("%w: count is 1, 2 or 3", ErrBrowserInput)
	}
	_, err := ParseRef(c.Ref)
	return c, err
}

func (x *opEnv) doClick(ctx context.Context, c Click) (*ActionResult, error) {
	e, err := x.locate(ctx, c.Ref)
	if err != nil {
		return nil, err
	}
	px, py, err := x.point(ctx, e)
	if err != nil {
		return nil, err
	}
	return x.act(ctx, e, func(ctx context.Context) error { return x.click(ctx, px, py, c.Button, c.Count) })
}

func (x *opEnv) doHover(ctx context.Context, ref string) (*ActionResult, error) {
	e, err := x.locate(ctx, ref)
	if err != nil {
		return nil, err
	}
	px, py, err := x.point(ctx, e)
	if err != nil {
		return nil, err
	}
	return x.act(ctx, e, func(ctx context.Context) error { return x.mouse(ctx, "mouseMoved", px, py, "", 0) })
}

// Typing is browser_type's arguments: the text replaces the field's own,
// and submit presses Enter after it.
type Typing struct {
	Ref, Text string
	Submit    bool
}

func (t Typing) check() error {
	if len([]rune(t.Text)) > maxTypeText {
		return fmt.Errorf("%w: text is longer than %d characters", ErrBrowserInput, maxTypeText)
	}
	_, err := ParseRef(t.Ref)
	return err
}

// focused checks, from the top document, that the element focused across
// the frame chain is e (ADR 0054).
func (x *opEnv) focused(ctx context.Context, e *elem) error {
	top, err := x.world(ctx)
	if err != nil {
		return err
	}
	var r struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Runtime.callFunctionOn", map[string]any{"functionDeclaration": focusScript, "executionContextId": top,
		"objectGroup": objectGroup}, &r); err != nil {
		return err
	}
	var d struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if r.Result.ObjectID == "" || x.c.Call(ctx, x.tab.Session, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d) != nil ||
		d.Node.BackendNodeID != e.backend {
		return notActionable("not_focused", e, "did not take the focus; the page moved it elsewhere, so take a new snapshot")
	}
	return nil
}

func (x *opEnv) doType(ctx context.Context, t Typing) (*ActionResult, error) {
	e, err := x.locate(ctx, t.Ref)
	if err != nil {
		return nil, err
	}
	if kind := secretKind(e.facts.Attrs); kind != "" {
		return nil, fmt.Errorf("%w: %s is %s; secrets are entered only by sign_in or by a person who takes over the computer", ErrRefused, t.Ref, kind)
	}
	if err := usable(e); err != nil {
		return nil, err
	}
	if !e.facts.Editable {
		return nil, notActionable("not_editable", e, "is not a text field")
	}
	if err := x.intoView(ctx, e); err != nil {
		return nil, err
	}
	s := x.tab.Session
	if valueTypes[e.facts.Type] {
		return x.act(ctx, e, func(ctx context.Context) error {
			ok := false
			if err := x.callOn(ctx, e.object, setValueScript, &ok, map[string]any{"value": t.Text}); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: %s did not take %q; a %s field takes its own format, such as 2026-03-31 for a date", ErrBrowserInput, t.Ref, t.Text, e.facts.Type)
			}
			if t.Submit {
				return x.key(ctx, namedKeys["enter"])
			}
			return nil
		})
	}
	if err := x.c.Call(ctx, s, "DOM.focus", map[string]any{"backendNodeId": e.backend}, nil); err != nil {
		return nil, notActionable("not_focused", e, "cannot take the focus")
	}
	if err := x.callOn(ctx, e.object, selectAllScript, nil); err != nil {
		return nil, err
	}
	if err := x.focused(ctx, e); err != nil {
		return nil, err
	}
	return x.act(ctx, e, func(ctx context.Context) error {
		if t.Text == "" {
			if err := x.key(ctx, namedKeys["backspace"]); err != nil {
				return err
			}
		} else if err := x.c.Call(ctx, s, "Input.insertText", map[string]any{"text": t.Text}, nil); err != nil {
			return err
		}
		if t.Submit {
			return x.key(ctx, namedKeys["enter"])
		}
		return nil
	})
}

func (x *opEnv) doSelect(ctx context.Context, ref, option string) (*ActionResult, error) {
	e, err := x.locate(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err := usable(e); err != nil {
		return nil, err
	}
	if e.facts.Tag != "select" {
		return nil, fmt.Errorf("%w: %s is not a list box (a select element); for another kind of list, click it, then click the option", ErrBrowserInput, ref)
	}
	if err := x.intoView(ctx, e); err != nil {
		return nil, err
	}
	var r struct {
		OK     bool   `json:"ok"`
		Label  string `json:"label"`
		Reason string `json:"reason"`
	}
	res, err := x.act(ctx, e, func(ctx context.Context) error {
		if err := x.callOn(ctx, e.object, selectScript, &r, map[string]any{"value": option}); err != nil {
			return err
		}
		switch {
		case r.Reason == "disabled":
			return fmt.Errorf("%w: option %q of %s is disabled", ErrBrowserInput, option, ref)
		case !r.OK:
			return fmt.Errorf("%w: %s has no option with the value or label %q; take a new snapshot to see its options", ErrBrowserInput, ref, option)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	res.Selected = oneLine(r.Label)
	return res, nil
}

func (x *opEnv) doCheck(ctx context.Context, ref string, want bool) (*ActionResult, error) {
	e, err := x.locate(ctx, ref)
	if err != nil {
		return nil, err
	}
	switch {
	case e.facts.Checked == nil:
		return nil, fmt.Errorf("%w: %s is not a checkbox, radio button or switch", ErrBrowserInput, ref)
	case *e.facts.Checked == want:
		res := x.result(ctx, false, "")
		res.Target, res.Checked = e.label, &want
		return res, nil
	case !want && e.facts.Type == "radio":
		return nil, fmt.Errorf("%w: %s is a radio button: uncheck it by checking another one of its group", ErrBrowserInput, ref)
	}
	px, py, err := x.point(ctx, e)
	if err != nil {
		return nil, err
	}
	res, err := x.act(ctx, e, func(ctx context.Context) error { return x.click(ctx, px, py, "left", 1) })
	if err != nil || res.Changed || res.Dialog != "" {
		// A new document or an open dialog leaves nothing to read back.
		return res, err
	}
	var f facts
	if x.callOn(ctx, e.object, inspectScript, &f) != nil || f.Checked == nil {
		return res, nil
	}
	if *f.Checked != want {
		verb := map[bool]string{true: "check", false: "uncheck"}[want]
		return nil, fmt.Errorf("%w: clicking %s did not %s it; take a new snapshot", ErrNotActionable, ref, verb)
	}
	res.Checked = &want
	return res, nil
}

// Scroll is browser_scroll's arguments: a reference alone scrolls it into
// view; a direction scrolls the page, or the element named, by most of
// the viewport.
type Scroll struct {
	Ref, Direction string
}

func (s Scroll) check() error {
	switch s.Direction {
	case "", "up", "down", "left", "right":
	default:
		return fmt.Errorf("%w: direction is up, down, left or right", ErrBrowserInput)
	}
	if s.Ref == "" {
		if s.Direction == "" {
			return fmt.Errorf("%w: give a ref, a direction, or both", ErrBrowserInput)
		}
		return nil
	}
	_, err := ParseRef(s.Ref)
	return err
}

func (x *opEnv) doScroll(ctx context.Context, s Scroll) (*ActionResult, error) {
	var e *elem
	if s.Ref != "" {
		var err error
		if e, err = x.locate(ctx, s.Ref); err != nil {
			return nil, err
		}
		if s.Direction == "" {
			if !e.facts.Visible {
				return nil, notActionable("hidden", e, "is not shown on the page")
			}
			return x.act(ctx, e, func(ctx context.Context) error { return x.intoView(ctx, e) })
		}
	}
	w, h, err := x.viewport(ctx)
	if err != nil {
		return nil, err
	}
	px, py := math.Floor(w/2), math.Floor(h/2)
	if e != nil {
		if px, py, err = x.point(ctx, e); err != nil {
			return nil, err
		}
	}
	dx, dy := 0.0, 0.0
	switch s.Direction {
	case "down":
		dy = h * scrollShare
	case "up":
		dy = -h * scrollShare
	case "right":
		dx = w * scrollShare
	case "left":
		dx = -w * scrollShare
	}
	return x.act(ctx, e, func(ctx context.Context) error {
		return x.c.Call(ctx, x.tab.Session, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": px, "y": py,
			"deltaX": math.Round(dx), "deltaY": math.Round(dy)}, nil)
	})
}

// DialogAnswer is browser_dialog's arguments: accept, with text for a
// prompt, or dismiss.
type DialogAnswer struct {
	Accept, Dismiss bool
	Text            string
}

func (a DialogAnswer) check() error {
	if a.Accept == a.Dismiss {
		return fmt.Errorf("%w: give exactly one of accept and dismiss", ErrBrowserInput)
	}
	if a.Dismiss && a.Text != "" {
		return fmt.Errorf("%w: text goes with accept, as a prompt's answer", ErrBrowserInput)
	}
	return nil
}

func (x *opEnv) doDialog(ctx context.Context, a DialogAnswer) (*ActionResult, error) {
	params := map[string]any{"accept": a.Accept}
	if a.Text != "" {
		params["promptText"] = a.Text
	}
	return x.act(ctx, nil, func(ctx context.Context) error {
		err := x.c.Call(ctx, x.tab.Session, "Page.handleJavaScriptDialog", params, nil)
		var e *cdp.Error
		if errors.As(err, &e) && x.tab.Dialog == "" {
			return fmt.Errorf("%w: no dialog is open on tab %s", ErrBrowserInput, x.tab.ID)
		}
		return err
	})
}

// keyDef is a key as Input.dispatchKeyEvent sends it.
type keyDef struct {
	key, code string
	vk        int
	text      string
	mods      int
}

// namedKeys are the keys browser_press sends by name (ADR 0054).
var namedKeys = map[string]keyDef{
	"enter":      {key: "Enter", code: "Enter", vk: 13, text: "\r"},
	"tab":        {key: "Tab", code: "Tab", vk: 9},
	"escape":     {key: "Escape", code: "Escape", vk: 27},
	"backspace":  {key: "Backspace", code: "Backspace", vk: 8},
	"delete":     {key: "Delete", code: "Delete", vk: 46},
	"space":      {key: " ", code: "Space", vk: 32, text: " "},
	"arrowup":    {key: "ArrowUp", code: "ArrowUp", vk: 38},
	"arrowdown":  {key: "ArrowDown", code: "ArrowDown", vk: 40},
	"arrowleft":  {key: "ArrowLeft", code: "ArrowLeft", vk: 37},
	"arrowright": {key: "ArrowRight", code: "ArrowRight", vk: 39},
	"home":       {key: "Home", code: "Home", vk: 36},
	"end":        {key: "End", code: "End", vk: 35},
	"pageup":     {key: "PageUp", code: "PageUp", vk: 33},
	"pagedown":   {key: "PageDown", code: "PageDown", vk: 34},
}

// Modifier bits of Input.dispatchKeyEvent.
const (
	modAlt   = 1
	modCtrl  = 2
	modMeta  = 4
	modShift = 8
)

var modifierKeys = map[string]int{"alt": modAlt, "control": modCtrl, "ctrl": modCtrl, "meta": modMeta, "shift": modShift}

// parseKey reads a key browser_press sends: a key name, or a chord of
// modifiers and a key, such as Control+A or Shift+Tab. A letter or digit
// goes only in a chord with Control, Alt or Meta, as typing is
// browser_type's, and pasting is refused: the clipboard may hold what a
// person copied.
func parseKey(s string) (keyDef, error) {
	bad := fmt.Errorf("%w: %q is not a key browser_press sends; use a key name (Enter, Tab, Escape, Backspace, Delete, Space, ArrowUp, "+
		"ArrowDown, ArrowLeft, ArrowRight, Home, End, PageUp, PageDown) or a chord such as Control+A or Shift+Tab, and type text with browser_type",
		ErrBrowserInput, s)
	parts := strings.Split(s, "+")
	mods := 0
	for _, m := range parts[:len(parts)-1] {
		bit := modifierKeys[strings.ToLower(strings.TrimSpace(m))]
		if bit == 0 || mods&bit != 0 {
			return keyDef{}, bad
		}
		mods |= bit
	}
	name := strings.TrimSpace(parts[len(parts)-1])
	k, ok := namedKeys[strings.ToLower(name)]
	if !ok {
		if len(name) != 1 || mods&^modShift == 0 {
			return keyDef{}, bad
		}
		c := name[0] | 0x20 // lower case
		switch {
		case c >= 'a' && c <= 'z':
			k = keyDef{key: string(c), code: "Key" + string(c-0x20), vk: int(c - 0x20)}
			if mods&modShift != 0 {
				k.key = string(c - 0x20)
			}
		case name[0] >= '0' && name[0] <= '9':
			k = keyDef{key: name, code: "Digit" + name, vk: int(name[0])}
		default:
			return keyDef{}, bad
		}
		if c == 'v' && mods&(modCtrl|modMeta) != 0 {
			return keyDef{}, fmt.Errorf("%w: browser_press does not paste: the clipboard may hold what a person copied; type text with browser_type", ErrBrowserInput)
		}
	}
	if mods&^modShift != 0 {
		k.text = "" // a shortcut, not text
	}
	k.mods = mods
	return k, nil
}

// key presses and releases a key.
func (x *opEnv) key(ctx context.Context, k keyDef) error {
	p := map[string]any{"type": "rawKeyDown", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.vk, "nativeVirtualKeyCode": k.vk, "modifiers": k.mods}
	if k.text != "" {
		p["type"], p["text"], p["unmodifiedText"] = "keyDown", k.text, k.text
	}
	if err := x.c.Call(ctx, x.tab.Session, "Input.dispatchKeyEvent", p, nil); err != nil {
		return err
	}
	return x.c.Call(ctx, x.tab.Session, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.key, "code": k.code,
		"windowsVirtualKeyCode": k.vk, "nativeVirtualKeyCode": k.vk, "modifiers": k.mods}, nil)
}

func (x *opEnv) doPress(ctx context.Context, k keyDef) (*ActionResult, error) {
	return x.act(ctx, nil, func(ctx context.Context) error { return x.key(ctx, k) })
}

// Field names that mark a secret (ADR 0054).
var (
	passwordName = regexp.MustCompile(`(?i)passw|passwd|\bpwd\b|passphrase`)
	cardName     = regexp.MustCompile(`(?i)card.?(number|num\b|no\b)|\bcc.?(number|num\b|no\b)|\bccn\b|\bcvv|\bcvc|\bcsc\b|expir|credit.?card|cardholder`)
	codeName     = regexp.MustCompile(`(?i)\botp|one.?time|\b2fa|\bmfa|totp|passcode|verif\w*.?code|auth\w*.?code|security.?code|sms.?code|\bpin\b|\bcode\b`)
	notCodeName  = regexp.MustCompile(`(?i)zip|postal|post.?code|promo|coupon|discount|voucher|gift|country|area|referr|invit|\bsku\b|product`)
)

// secretKind names the kind of secret a field holds, judged from its
// attributes (name, value pairs), or is "" for a field that holds none: a
// password, a one-time code (autocomplete=one-time-code, or code-like by
// name and length) or a payment card. Such a field's value is never shown
// and nothing is typed into it.
func secretKind(attrs []string) string {
	a := map[string]string{}
	for i := 0; i+1 < len(attrs); i += 2 {
		a[strings.ToLower(attrs[i])] = attrs[i+1]
	}
	ac := strings.ToLower(a["autocomplete"])
	hint := strings.Join([]string{a["name"], a["id"], a["placeholder"], a["aria-label"]}, " ")
	switch {
	case strings.EqualFold(a["type"], "password") || strings.Contains(ac, "password") || passwordName.MatchString(hint):
		return "a password field"
	case strings.Contains(ac, "one-time-code"):
		return "a one-time code field"
	case strings.Contains(ac, "cc-") || cardName.MatchString(hint):
		return "a payment card field"
	case codeName.MatchString(hint) && !notCodeName.MatchString(hint) && shortField(a):
		return "a one-time code field"
	}
	return ""
}

// shortField is a field sized for a code: at most 8 characters, or
// numeric.
func shortField(a map[string]string) bool {
	if n, err := strconv.Atoi(strings.TrimSpace(a["maxlength"])); err == nil && n > 0 && n <= 8 {
		return true
	}
	im, typ := strings.ToLower(a["inputmode"]), strings.ToLower(a["type"])
	return im == "numeric" || im == "decimal" || typ == "number" || typ == "tel"
}
