package computer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"icaro/internal/computer/cdp"
)

// Settle bounds (ADR 0054): quiet for settleQuiet with no DOM mutation,
// at most settleAction after an action and settleNav after a navigation,
// longer while aria-busy.
const (
	settleQuiet  = 150 * time.Millisecond
	settleAction = 2 * time.Second
	settleNav    = 10 * time.Second
	// maxBoxes bounds the elements whose boxes a snapshot reads to order
	// the viewport first.
	maxBoxes = 400
)

// settleScript waits in an isolated world until the document has loaded
// and no mutation happened for quiet ms, while nothing is aria-busy, or
// until max ms. It reads nothing from the page but those signals.
const settleScript = `function(quiet, max) {
  return new Promise(resolve => {
    const start = Date.now();
    let timer = 0;
    const finish = () => { observer.disconnect(); clearTimeout(timer); resolve(document.readyState); };
    const busy = () => document.readyState !== 'complete' || document.querySelector('[aria-busy="true"]') !== null;
    const check = () => { if (Date.now() - start >= max) { finish(); return; } if (busy()) { arm(); return; } finish(); };
    const arm = () => { clearTimeout(timer); timer = setTimeout(check, quiet); };
    const observer = new MutationObserver(arm);
    observer.observe(document, {subtree: true, childList: true, attributes: true, characterData: true});
    arm();
  });
}`

// ActionResult is what a navigation or an action reports.
type ActionResult struct {
	Tab   string `json:"tab"`
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
	// Changed is true when a new document loaded.
	Changed bool `json:"document_changed"`
	// Error is why the page did not load, when it did not.
	Error string `json:"error,omitempty"`
	// Target is the role and name of the element acted on.
	Target string `json:"target,omitempty"`
	// Dialog is a JavaScript dialog the action opened, which holds the
	// page until browser_dialog answers it.
	Dialog string `json:"dialog,omitempty"`
	// Selected is the label of the option browser_select picked.
	Selected string `json:"selected,omitempty"`
	// Checked is the state browser_check left.
	Checked *bool `json:"checked,omitempty"`
	// Downloads names the downloads the action began; browser_downloads
	// tells when each is saved in /workspace/downloads.
	Downloads []string `json:"downloads_started,omitempty"`
	// FileChooser is a file chooser the action opened, which waits for
	// browser_upload.
	FileChooser string `json:"file_chooser,omitempty"`
	// Files are the workspace files browser_upload gave the input.
	Files []string `json:"files,omitempty"`
}

// createTarget opens a new target for the op's tab and loads url in it;
// loadErr says why the page did not load, when it did not.
func (x *opEnv) createTarget(ctx context.Context, url string) (loadErr string, err error) {
	var r struct {
		TargetID string `json:"targetId"`
	}
	if err := x.c.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
		return "", err
	}
	x.tab.Target, x.tab.Session = r.TargetID, ""
	x.update.target = &r.TargetID
	if err := x.session(ctx); err != nil {
		return "", err
	}
	if url == "about:blank" {
		return "", nil
	}
	_, loadErr, err = x.navigate(ctx, url)
	return loadErr, err
}

// session attaches to the tab's target when the op has no session yet.
func (x *opEnv) session(ctx context.Context) error {
	if x.tab.Session != "" {
		return nil
	}
	var r struct {
		SessionID string `json:"sessionId"`
	}
	if err := x.c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": x.tab.Target, "flatten": true}, &r); err != nil {
		return err
	}
	x.tab.Session = r.SessionID
	x.update.session = &r.SessionID
	for _, m := range []string{"Page.enable", "DOM.enable", "Accessibility.enable"} {
		if err := x.c.Call(ctx, r.SessionID, m, nil, nil); err != nil {
			return err
		}
	}
	// A file chooser the page opens is reported, never shown: no one at
	// the screen would answer it, and browser_upload does.
	return x.c.Call(ctx, r.SessionID, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}, nil)
}

func isNavigation(ev cdp.Event) bool {
	switch ev.Method {
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ParentID string `json:"parentId"`
			} `json:"frame"`
		}
		return json.Unmarshal(ev.Params, &p) == nil && p.Frame.ParentID == ""
	case "Page.navigatedWithinDocument":
		return true
	}
	return false
}

// navigate loads url in the tab and waits for it to settle; changed is
// whether a new document loaded (not a move within the document). A page
// that does not load is reported in loadErr, not as an error: the tab
// shows the browser's error page.
func (x *opEnv) navigate(ctx context.Context, url string) (changed bool, loadErr string, err error) {
	nav := x.expect(ctx, x.tab.Session, isNavigation)
	var r struct {
		ErrorText string `json:"errorText"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
		return false, "", err
	}
	changed = x.awaitNavigation(ctx, nav)
	if r.ErrorText != "" {
		loadErr = fmt.Sprintf("the page did not load: %s", r.ErrorText)
	}
	return changed, loadErr, nil
}

// awaitNavigation waits for the navigation to commit, then for the page
// to settle.
func (x *opEnv) awaitNavigation(ctx context.Context, nav <-chan cdp.Event) bool {
	changed := false
	t := time.NewTimer(navTimeout)
	defer t.Stop()
	select {
	case ev := <-nav:
		changed = ev.Method == "Page.frameNavigated"
	case <-t.C:
	case <-ctx.Done():
		return false
	}
	x.settle(ctx, settleNav)
	return changed
}

// settle waits for the page to settle (ADR 0054). It is best effort: a
// document replaced while it waits is waited for once more.
func (x *opEnv) settle(ctx context.Context, max time.Duration) {
	for range 2 {
		world, err := x.world(ctx)
		if err == nil {
			err = x.c.Call(ctx, x.tab.Session, "Runtime.callFunctionOn", map[string]any{
				"functionDeclaration": settleScript, "executionContextId": world,
				"arguments":    []map[string]any{{"value": settleQuiet.Milliseconds()}, {"value": max.Milliseconds()}},
				"awaitPromise": true, "returnByValue": true,
			}, nil)
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		select {
		case <-time.After(settleQuiet):
		case <-ctx.Done():
			return
		}
	}
}

// frameTree is Page.getFrameTree's frame tree.
type frameTree struct {
	Frame struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"frame"`
	ChildFrames []frameTree `json:"childFrames"`
}

type frameRef struct{ id, url string }

// frames lists the tab's frames, the top one first, in document order.
func (x *opEnv) frames(ctx context.Context) ([]frameRef, error) {
	var r struct {
		FrameTree frameTree `json:"frameTree"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Page.getFrameTree", nil, &r); err != nil {
		return nil, err
	}
	var out []frameRef
	var walk func(f frameTree, depth int)
	walk = func(f frameTree, depth int) {
		if depth > 32 {
			return
		}
		out = append(out, frameRef{id: f.Frame.ID, url: f.Frame.URL})
		for _, c := range f.ChildFrames {
			walk(c, depth+1)
		}
	}
	walk(r.FrameTree, 0)
	return out, nil
}

// world creates an isolated world in the tab's top frame, where the
// daemon's own checks run, apart from the page's scripts.
func (x *opEnv) world(ctx context.Context) (int64, error) {
	fs, err := x.frames(ctx)
	if err != nil {
		return 0, err
	}
	var r struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	err = x.c.Call(ctx, x.tab.Session, "Page.createIsolatedWorld", map[string]any{"frameId": fs[0].id, "worldName": "icaro"}, &r)
	return r.ExecutionContextID, err
}

// info reads the tab's URL and title from its target.
func (x *opEnv) info(ctx context.Context) (url, title string) {
	var r struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	if err := x.c.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": x.tab.Target}, &r); err != nil {
		return x.tab.URL, x.tab.Title
	}
	return r.TargetInfo.URL, r.TargetInfo.Title
}

func (x *opEnv) result(ctx context.Context, changed bool, loadErr string) *ActionResult {
	url, title := x.info(ctx)
	x.update.url, x.update.title = &url, &title
	return &ActionResult{Tab: x.tab.ID, URL: RedactURL(url), Title: oneLine(title), Changed: changed, Error: loadErr}
}

// Navigation is where browser_navigate moves a tab: a URL, or back,
// forward or reload.
type Navigation struct {
	URL                   string
	Back, Forward, Reload bool
}

func (n Navigation) check() error {
	set := 0
	for _, b := range []bool{n.URL != "", n.Back, n.Forward, n.Reload} {
		if b {
			set++
		}
	}
	if set != 1 {
		return fmt.Errorf("%w: give exactly one of url, back, forward and reload", ErrBrowserInput)
	}
	if n.URL != "" {
		return CheckURL(n.URL)
	}
	return nil
}

// opNavigate moves the tab; a closed or fenced tab is reopened, at the
// URL given or its saved one.
func opNavigate(n Navigation) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		if x.tab.Target == "" {
			url := n.URL
			if url == "" {
				if n.Back || n.Forward {
					return nil, fmt.Errorf("%w: tab %s is not open, so it has no history; navigate it to a URL", ErrBrowserInput, x.tab.ID)
				}
				url = x.tab.URL
				if CheckURL(url) != nil {
					url = "about:blank"
				}
			}
			loadErr, err := x.createTarget(ctx, url)
			if err != nil {
				return nil, err
			}
			return x.result(ctx, true, loadErr), nil
		}
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		if n.URL != "" {
			changed, loadErr, err := x.navigate(ctx, n.URL)
			if err != nil {
				return nil, err
			}
			return x.result(ctx, changed, loadErr), nil
		}
		nav := x.expect(ctx, x.tab.Session, isNavigation)
		if n.Reload {
			if err := x.c.Call(ctx, x.tab.Session, "Page.reload", nil, nil); err != nil {
				return nil, err
			}
		} else {
			var h struct {
				CurrentIndex int `json:"currentIndex"`
				Entries      []struct {
					ID int64 `json:"id"`
				} `json:"entries"`
			}
			if err := x.c.Call(ctx, x.tab.Session, "Page.getNavigationHistory", nil, &h); err != nil {
				return nil, err
			}
			i := h.CurrentIndex - 1
			if n.Forward {
				i = h.CurrentIndex + 1
			}
			if i < 0 || i >= len(h.Entries) {
				return nil, fmt.Errorf("%w: there is no page to go %s to", ErrBrowserInput, map[bool]string{true: "forward", false: "back"}[n.Forward])
			}
			if err := x.c.Call(ctx, x.tab.Session, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil); err != nil {
				return nil, err
			}
		}
		return x.result(ctx, x.awaitNavigation(ctx, nav), ""), nil
	}
}

func opOpen(url string) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		loadErr, err := x.createTarget(ctx, url)
		if err != nil {
			return nil, err
		}
		return x.result(ctx, true, loadErr), nil
	}
}

func opClose(ctx context.Context, x *opEnv) (any, error) {
	if x.tab.Target != "" {
		if err := x.c.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": x.tab.Target}, nil); err != nil {
			return nil, err
		}
	}
	x.update.closed = true
	return nil, nil
}

// snapshotOut is a snapshot with the page's origin, for the envelope.
type snapshotOut struct {
	Text, URL string
	Image     []byte
	// NoImage says why an image asked for is missing.
	NoImage string
}

// maxImageWidth caps the width of a snapshot's image (ADR 0054, settled
// question 1).
const maxImageWidth = 1280

// opSnapshot reads the page's accessibility tree into a snapshot (ADR
// 0054), redacting values the agent must not see; with image it adds a
// capture of the viewport.
func opSnapshot(redact func(string) string, image bool) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		s, err := x.snapshot(ctx, redact)
		if err != nil || !image {
			return s, err
		}
		if x.tab.Dialog != "" {
			// The page draws nothing until the dialog is answered.
			s.NoImage = "the page waits for a dialog"
			return s, nil
		}
		if s.Image, err = x.viewportImage(ctx); err != nil {
			return nil, err
		}
		return s, nil
	}
}

// viewportImage captures the viewport, scaled down to maxImageWidth.
func (x *opEnv) viewportImage(ctx context.Context) ([]byte, error) {
	var m struct {
		CSSLayoutViewport struct {
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
			PageX        float64 `json:"pageX"`
			PageY        float64 `json:"pageY"`
		} `json:"cssLayoutViewport"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Page.getLayoutMetrics", nil, &m); err != nil {
		return nil, err
	}
	v := m.CSSLayoutViewport
	if v.ClientWidth <= maxImageWidth || v.ClientHeight <= 0 {
		return x.capture(ctx, nil)
	}
	return x.capture(ctx, map[string]any{"x": v.PageX, "y": v.PageY, "width": v.ClientWidth, "height": v.ClientHeight,
		"scale": maxImageWidth / v.ClientWidth})
}

// capture takes a PNG of the viewport, or of clip on the page. Every
// capture of a page goes through here, so a rule that refuses one
// (ADR 0055) refuses them all.
func (x *opEnv) capture(ctx context.Context, clip map[string]any) ([]byte, error) {
	params := map[string]any{"format": "png"}
	if clip != nil {
		params["clip"] = clip
	}
	var r struct {
		Data string `json:"data"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Page.captureScreenshot", params, &r); err != nil {
		return nil, err
	}
	png, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		return nil, fmt.Errorf("the screenshot was not valid: %w", err)
	}
	return png, nil
}

// snapshot reads the page. While a JavaScript dialog is open the page
// answers nothing else, so the snapshot shows only the dialog.
func (x *opEnv) snapshot(ctx context.Context, redact func(string) string) (*snapshotOut, error) {
	url, title := x.info(ctx)
	p := page{URL: url, Title: title, Rev: x.tab.Rev, Dialog: x.tab.Dialog, Chooser: x.tab.Chooser.line()}
	if p.Dialog != "" {
		text := redact(formatSnapshot(p, nil) + "(the page waits for the dialog: answer it with browser_dialog)\n")
		x.update.last = &text
		return &snapshotOut{Text: text, URL: url}, nil
	}
	fs, err := x.frames(ctx)
	if err != nil {
		return nil, err
	}
	var elems []element
	var ids []string
	for i, f := range fs {
		if isChallenge(f.url, title) {
			p.Challenge = true
		}
		if len(ids) == maxSnapshotFrames {
			p.FramesLeft++
			continue
		}
		params := map[string]any{}
		if i > 0 {
			params["frameId"] = f.id
		}
		var tree struct {
			Nodes []axNode `json:"nodes"`
		}
		if err := x.c.Call(ctx, x.tab.Session, "Accessibility.getFullAXTree", params, &tree); err != nil {
			if i == 0 {
				return nil, err
			}
			// A frame in another process is out of reach here.
			p.FramesLeft++
			continue
		}
		elems = append(elems, candidates(len(ids), frameNodes{Nodes: tree.Nodes})...)
		ids = append(ids, f.id)
	}
	x.dropSecretValues(ctx, elems)
	x.markViewport(ctx, elems)
	text := redact(formatSnapshot(p, elems))
	x.update.frames = ids
	x.update.last = &text
	if text == x.tab.Last {
		return &snapshotOut{Text: fmt.Sprintf("(page unchanged)   rev %d\n", x.tab.Rev), URL: url}, nil
	}
	return &snapshotOut{Text: text, URL: url}, nil
}

// dropSecretValues removes the values of secret fields (secretKind) and
// values that are only mask characters.
func (x *opEnv) dropSecretValues(ctx context.Context, elems []element) {
	for i := range elems {
		e := &elems[i]
		if e.value == "" {
			continue
		}
		if strings.Trim(e.value, "•*●") == "" {
			e.value = ""
			continue
		}
		var r struct {
			Node struct {
				Attributes []string `json:"attributes"`
			} `json:"node"`
		}
		if err := x.c.Call(ctx, x.tab.Session, "DOM.describeNode", map[string]any{"backendNodeId": e.backend}, &r); err != nil || secretKind(r.Node.Attributes) != "" {
			e.value = "" // when in doubt, leave it out
		}
	}
}

// markViewport marks the elements whose box meets the viewport, reading
// at most maxBoxes boxes, eight at a time.
func (x *opEnv) markViewport(ctx context.Context, elems []element) {
	var m struct {
		CSSLayoutViewport struct {
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
		} `json:"cssLayoutViewport"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "Page.getLayoutMetrics", nil, &m); err != nil {
		return
	}
	w, h := m.CSSLayoutViewport.ClientWidth, m.CSSLayoutViewport.ClientHeight
	n := min(len(elems), maxBoxes)
	type hit struct {
		i  int
		in bool
	}
	hits := make(chan hit)
	sem := make(chan struct{}, 8)
	for i := range n {
		go func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			box, err := x.box(ctx, elems[i].backend)
			hits <- hit{i, err == nil && box.meets(w, h)}
		}()
	}
	for range n {
		r := <-hits
		elems[r.i].inView = r.in
	}
}

// box is an element's border box in viewport coordinates.
type box struct{ x0, y0, x1, y1 float64 }

func (b box) meets(w, h float64) bool {
	return b.x1 > 0 && b.y1 > 0 && b.x0 < w && b.y0 < h && b.x1 > b.x0 && b.y1 > b.y0
}

func (x *opEnv) box(ctx context.Context, backend int64) (box, error) {
	var r struct {
		Model struct {
			Border []float64 `json:"border"`
		} `json:"model"`
	}
	if err := x.c.Call(ctx, x.tab.Session, "DOM.getBoxModel", map[string]any{"backendNodeId": backend}, &r); err != nil {
		return box{}, err
	}
	q := r.Model.Border
	if len(q) != 8 {
		return box{}, errors.New("no box")
	}
	b := box{x0: math.Inf(1), y0: math.Inf(1), x1: math.Inf(-1), y1: math.Inf(-1)}
	for i := 0; i < 8; i += 2 {
		b.x0, b.x1 = math.Min(b.x0, q[i]), math.Max(b.x1, q[i])
		b.y0, b.y1 = math.Min(b.y0, q[i+1]), math.Max(b.y1, q[i+1])
	}
	return b, nil
}

// resolveRef checks a reference against the tab and returns its node and
// its frame's id.
func (x *opEnv) resolveRef(ref string) (int64, string, error) {
	r, err := ParseRef(ref)
	if err != nil {
		return 0, "", err
	}
	if r.Rev != x.tab.Rev {
		return 0, "", fmt.Errorf("%w: %s is from revision %d of the page, which is now at revision %d; take a new snapshot", ErrStale, ref, r.Rev, x.tab.Rev)
	}
	if r.Frame >= len(x.tab.Frames) {
		return 0, "", fmt.Errorf("%w: %s names a frame the last snapshot did not show; take a new snapshot", ErrStale, ref)
	}
	return r.Backend, x.tab.Frames[r.Frame], nil
}

// opScreenshot captures the viewport, or one element.
func opScreenshot(ref string) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		var clip map[string]any
		if ref != "" {
			backend, _, err := x.resolveRef(ref)
			if err != nil {
				return nil, err
			}
			if err := x.c.Call(ctx, x.tab.Session, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": backend}, nil); err != nil {
				return nil, fmt.Errorf("%w: %s is no longer in the page; take a new snapshot", ErrStale, ref)
			}
			b, err := x.box(ctx, backend)
			if err != nil {
				return nil, fmt.Errorf("%w: %s has no box on the page", ErrBrowserInput, ref)
			}
			var m struct {
				CSSLayoutViewport struct {
					PageX float64 `json:"pageX"`
					PageY float64 `json:"pageY"`
				} `json:"cssLayoutViewport"`
			}
			if err := x.c.Call(ctx, x.tab.Session, "Page.getLayoutMetrics", nil, &m); err != nil {
				return nil, err
			}
			clip = map[string]any{"x": b.x0 + m.CSSLayoutViewport.PageX, "y": b.y0 + m.CSSLayoutViewport.PageY,
				"width": b.x1 - b.x0, "height": b.y1 - b.y0, "scale": 1}
		}
		png, err := x.capture(ctx, clip)
		if err != nil {
			return nil, err
		}
		url, _ := x.info(ctx)
		return &snapshotOut{Image: png, URL: url}, nil
	}
}

// Condition is what browser_wait waits for: text on the page, an
// element, or a URL.
type Condition struct {
	Text, Ref, URL string
	Timeout        time.Duration
}

func (c Condition) check() error {
	set := 0
	for _, s := range []string{c.Text, c.Ref, c.URL} {
		if s != "" {
			set++
		}
	}
	if set != 1 {
		return fmt.Errorf("%w: give exactly one of text, ref and url", ErrBrowserInput)
	}
	if c.Timeout <= 0 || c.Timeout > maxWait {
		return fmt.Errorf("%w: the timeout must be between 1 and %d seconds", ErrBrowserInput, int(maxWait.Seconds()))
	}
	return nil
}

// opWait polls the page until the condition holds or the timeout ends.
func opWait(c Condition) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		res, err := x.wait(ctx, c)
		if err != nil {
			return nil, err
		}
		return res, nil
	}
}

func (x *opEnv) wait(ctx context.Context, c Condition) (*ActionResult, error) {
	var backend int64
	if c.Ref != "" {
		var err error
		if backend, _, err = x.resolveRef(c.Ref); err != nil {
			return nil, err
		}
	}
	deadline := time.Now().Add(c.Timeout)
	for {
		if x.met(ctx, c, backend) {
			return x.result(ctx, false, ""), nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: the condition did not hold within %s", ErrBrowserInput, c.Timeout)
		}
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (x *opEnv) met(ctx context.Context, c Condition, backend int64) bool {
	switch {
	case c.URL != "":
		url, _ := x.info(ctx)
		return strings.Contains(url, c.URL)
	case c.Ref != "":
		b, err := x.box(ctx, backend)
		return err == nil && b.x1 > b.x0 && b.y1 > b.y0
	}
	var tree struct {
		Nodes []axNode `json:"nodes"`
	}
	if x.c.Call(ctx, x.tab.Session, "Accessibility.getFullAXTree", nil, &tree) != nil {
		return false
	}
	want := strings.ToLower(c.Text)
	return slices.ContainsFunc(tree.Nodes, func(n axNode) bool {
		return !n.Ignored && (strings.Contains(strings.ToLower(n.Name.text()), want) || strings.Contains(strings.ToLower(n.Value.text()), want))
	})
}
