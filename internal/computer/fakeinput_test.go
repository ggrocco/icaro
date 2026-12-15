package computer

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"icaro/internal/computer/cdp"
)

// fakeEl is an element the acting tools reach in the fake browser.
type fakeEl struct {
	// facts are inspectScript's answer; nil is an element no longer in
	// the document.
	facts      map[string]any
	parent     int64
	label      int64  // the control a label is for
	frame      string // its frame, when not the top one
	role, name string
	options    []fakeOption
	// click is what a click does: load a URL, "alert:<message>",
	// "toggle", "vanish" (it leaves the document), "download" (a load that
	// stops without a new document), "slow:<URL>" (a load that commits
	// later) or "chooser:<backend>:<mode>" (a file chooser for an input
	// opens).
	click string
	// enter is a URL Enter loads while the element has the focus.
	enter string
	// steal is where the focus goes when the element takes it; -1 is
	// nowhere.
	steal int64
	// rejects makes the element refuse a value set by script.
	rejects bool
	value   string
	// A "download" click with file downloads data under that name, or
	// reports size bytes coming; cancel has the page cancel it.
	file, data string
	size       int64
	cancel     bool
}

// fakeUpload is a DOM.setFileInputFiles: the input, and each file's
// name and data as the browser would read them.
type fakeUpload struct {
	backend            int64
	paths, names, data []string
}

type fakeOption struct {
	value, label string
	disabled     bool
}

// pageBlocking are the methods an open dialog holds.
var pageBlocking = map[string]bool{"Runtime.callFunctionOn": true, "Runtime.releaseObjectGroup": true, "Input.dispatchMouseEvent": true,
	"Input.dispatchKeyEvent": true, "Input.insertText": true, "Accessibility.getFullAXTree": true, "DOM.resolveNode": true, "DOM.focus": true}

func obj(backend int64) string { return "obj:" + strconv.FormatInt(backend, 10) }

func objBackend(id string) int64 {
	n, _ := strconv.ParseInt(strings.TrimPrefix(id, "obj:"), 10, 64)
	return n
}

func value(v any) map[string]any {
	return map[string]any{"result": map[string]any{"type": "object", "value": v}}
}

// call answers Runtime.callFunctionOn for the daemon's scripts.
func (f *fakeChrome) call(m cdp.Message, pg *fakePage) (any, error) {
	var p struct {
		FunctionDeclaration string `json:"functionDeclaration"`
		ObjectID            string `json:"objectId"`
		Arguments           []struct {
			Value    any    `json:"value"`
			ObjectID string `json:"objectId"`
		} `json:"arguments"`
	}
	_ = json.Unmarshal(m.Params, &p)
	d := f.docOf(pg)
	b := objBackend(p.ObjectID)
	el := d.els[b]
	switch p.FunctionDeclaration {
	case settleScript:
		return value("complete"), nil
	case inspectScript:
		if el == nil || el.facts == nil {
			return value(map[string]any{"connected": false}), nil
		}
		if el.facts["garbage"] == true {
			return value("not facts"), nil
		}
		out := map[string]any{"connected": true}
		for k, v := range el.facts {
			out[k] = v
		}
		return value(out), nil
	case hitScript:
		if h := d.els[objBackend(p.Arguments[0].ObjectID)]; h != nil && h.facts["throw"] == true {
			return map[string]any{"result": map[string]any{"type": "object"}, "exceptionDetails": map[string]any{"text": "Uncaught TypeError"}}, nil
		}
		for n := objBackend(p.Arguments[0].ObjectID); n != 0 && d.els[n] != nil; n = d.els[n].parent {
			if n == b || d.els[n].label == b {
				return value(true), nil
			}
		}
		return value(false), nil
	case focusScript:
		if f.focused == 0 {
			return map[string]any{"result": map[string]any{"type": "object", "subtype": "null", "value": nil}}, nil
		}
		return map[string]any{"result": map[string]any{"type": "object", "objectId": obj(f.focused)}}, nil
	case selectAllScript:
		return map[string]any{"result": map[string]any{"type": "undefined"}}, nil
	case setValueScript:
		v, _ := p.Arguments[0].Value.(string)
		if el.rejects {
			return value(false), nil
		}
		el.value = v
		return value(true), nil
	case selectScript:
		want, _ := p.Arguments[0].Value.(string)
		for _, o := range el.options {
			if o.value == want || strings.EqualFold(o.label, want) {
				if o.disabled {
					return value(map[string]any{"ok": false, "reason": "disabled"}), nil
				}
				el.value = o.value
				return value(map[string]any{"ok": true, "label": o.label}), nil
			}
		}
		return value(map[string]any{"ok": false, "reason": "missing"}), nil
	}
	return nil, fakeErr("unknown function")
}

// hitAt is the element a hit test at x, y finds: the first on top that
// covers the point, or else the smallest box around it.
func hitAt(d *fakeDoc, x, y float64) int64 {
	in := func(b int64) bool {
		q, ok := d.boxes[b]
		return ok && x >= q[0] && x <= q[2] && y >= q[1] && y <= q[5]
	}
	for _, b := range d.onTop {
		if in(b) {
			return b
		}
	}
	best, area := int64(0), math.Inf(1)
	for b, q := range d.boxes {
		if a := (q[2] - q[0]) * (q[5] - q[1]); in(b) && (a < area || (a == area && b < best)) {
			best, area = b, a
		}
	}
	return best
}

// input answers the methods of the acting tools; ok is false for a
// method it does not know.
func (f *fakeChrome) input(m cdp.Message, pg *fakePage, backend int64, evs *[][]byte) (res any, err error, ok bool) {
	if m.Method == "Target.activateTarget" {
		return nil, nil, true
	}
	if pg == nil {
		return nil, nil, false
	}
	d := f.docOf(pg)
	if strings.HasPrefix(m.Method, "Input.") {
		for i := range f.noise {
			info := f.info(pg)
			info["title"] = fmt.Sprintf("noise %d", i)
			*evs = append(*evs, event("Target.targetInfoChanged", "", map[string]any{"targetInfo": info}))
		}
	}
	switch m.Method {
	case "Runtime.releaseObjectGroup":
		return nil, nil, true
	case "DOM.resolveNode":
		if d.els[backend] == nil {
			return nil, fakeErr("No node with given id found"), true
		}
		return map[string]any{"object": map[string]any{"type": "object", "objectId": obj(backend)}}, nil, true
	case "DOM.getContentQuads":
		q, ok := d.boxes[backend]
		if !ok {
			return nil, fakeErr("Could not compute content quads."), true
		}
		return map[string]any{"quads": [][]float64{{1, 2, 3}, q}}, nil, true
	case "DOM.getNodeForLocation":
		var q struct{ X, Y float64 }
		_ = json.Unmarshal(m.Params, &q)
		b := hitAt(d, q.X, q.Y)
		if b == 0 {
			return nil, fakeErr("No node found at given location"), true
		}
		frame := pg.id
		if el := d.els[b]; el != nil && el.frame != "" {
			frame = el.frame
		}
		return map[string]any{"backendNodeId": b, "frameId": frame}, nil, true
	case "Accessibility.getPartialAXTree":
		el := d.els[backend]
		if el == nil {
			return nil, fakeErr("Node not found"), true
		}
		return map[string]any{"nodes": []axNode{node("9", "", "generic", "", 9999), node("1", "", el.role, el.name, backend)}}, nil, true
	case "DOM.focus":
		el := d.els[backend]
		if el == nil {
			return nil, fakeErr("Element is not focusable"), true
		}
		f.focused = backend
		if el.steal != 0 {
			f.focused = max(el.steal, 0)
		}
		return nil, nil, true
	case "Input.dispatchMouseEvent":
		var q struct {
			Type, Button string
			X, Y         float64
		}
		_ = json.Unmarshal(m.Params, &q)
		if q.Type == "mouseReleased" && q.Button == "left" {
			b := hitAt(d, q.X, q.Y)
			f.clicks = append(f.clicks, b)
			f.effect(d, pg, m.SessionID, b, evs)
		}
		return nil, nil, true
	case "Input.dispatchKeyEvent":
		var q struct{ Type, Text string }
		_ = json.Unmarshal(m.Params, &q)
		if el := d.els[f.focused]; q.Type == "keyDown" && q.Text == "\r" && el != nil && el.enter != "" {
			f.load(pg, m.SessionID, el.enter, evs)
		}
		return nil, nil, true
	case "Input.insertText":
		var q struct{ Text string }
		_ = json.Unmarshal(m.Params, &q)
		if el := d.els[f.focused]; el != nil {
			el.value = q.Text
		}
		return nil, nil, true
	case "DOM.setFileInputFiles":
		var q struct {
			Files   []string `json:"files"`
			Backend int64    `json:"backendNodeId"`
		}
		_ = json.Unmarshal(m.Params, &q)
		if d.els[q.Backend] == nil {
			return nil, fakeErr("No node with given id found"), true
		}
		up := fakeUpload{backend: q.Backend, paths: q.Files}
		for _, p := range q.Files {
			rel, ok := strings.CutPrefix(p, "/computer/uploads/")
			if !ok {
				return nil, fakeErr("not staged: " + p), true
			}
			b, err := os.ReadFile(filepath.Join(f.uploadDir, filepath.FromSlash(rel)))
			if err != nil {
				return nil, fakeErr(err.Error()), true
			}
			up.names, up.data = append(up.names, filepath.Base(rel)), append(up.data, string(b))
		}
		f.uploads = append(f.uploads, up)
		return nil, nil, true
	case "Page.handleJavaScriptDialog":
		if !f.dialog {
			return nil, fakeErr("No dialog is showing"), true
		}
		f.dialog = false
		*evs = append(*evs, event("Page.javascriptDialogClosed", m.SessionID, map[string]any{"result": true}))
		*evs = append(*evs, f.blocked...)
		f.blocked = nil
		return nil, nil, true
	}
	return nil, nil, false
}

// effect does what a click on b does: a label acts for its control, and
// a node with no effect of its own for its parent.
func (f *fakeChrome) effect(d *fakeDoc, pg *fakePage, session string, b int64, evs *[][]byte) {
	el := d.els[b]
	for el != nil && el.label == 0 && el.click == "" && el.parent != 0 {
		el = d.els[el.parent]
	}
	if el != nil && el.label != 0 {
		el = d.els[el.label]
	}
	if el == nil {
		return
	}
	switch c := el.click; {
	case c == "":
	case c == "toggle":
		el.facts["checked"] = el.facts["checked"] != true
	case c == "vanish":
		el.facts = nil
	case strings.HasPrefix(c, "alert:"):
		f.dialog = true
		*evs = append(*evs, event("Page.javascriptDialogOpening", session, map[string]any{"type": "alert", "message": strings.TrimPrefix(c, "alert:")}))
	case strings.HasPrefix(c, "chooser:"):
		_, spec, _ := strings.Cut(c, ":")
		backend, mode, _ := strings.Cut(spec, ":")
		b, _ := strconv.ParseInt(backend, 10, 64)
		*evs = append(*evs, event("Page.fileChooserOpened", session, map[string]any{"frameId": pg.id, "mode": mode, "backendNodeId": b}))
	case c == "download":
		*evs = append(*evs, event("Page.frameStartedLoading", session, map[string]any{"frameId": pg.id}))
		if el.file != "" {
			f.download(pg, el, evs)
		}
		*evs = append(*evs, event("Page.frameStoppedLoading", session, map[string]any{"frameId": pg.id}))
	case strings.HasPrefix(c, "slow:"):
		*evs = append(*evs, event("Page.frameStartedLoading", session, map[string]any{"frameId": pg.id}))
		go func() {
			time.Sleep(300 * time.Millisecond)
			f.mu.Lock()
			var later [][]byte
			f.goTo(pg, session, strings.TrimPrefix(c, "slow:"), true, &later)
			conn := f.conn
			f.mu.Unlock()
			f.wmu.Lock()
			defer f.wmu.Unlock()
			for _, b := range later {
				if cdp.WriteFrame(conn, b) != nil {
					return
				}
			}
		}()
	default:
		f.load(pg, session, c, evs)
	}
}

// download is a download el begins: its events, and its file, written
// under its id as the browser writes it.
func (f *fakeChrome) download(pg *fakePage, el *fakeEl, evs *[][]byte) {
	f.guids++
	guid := fmt.Sprintf("%08d-0000-4000-8000-%012d", f.guids, f.guids)
	frame := pg.id
	if el.frame != "" {
		frame = el.frame
	}
	total := int64(len(el.data))
	if el.size != 0 {
		total = el.size
	}
	*evs = append(*evs, event("Browser.downloadWillBegin", "", map[string]any{"frameId": frame, "guid": guid,
		"url": pg.url() + "/files/" + el.file, "suggestedFilename": el.file}),
		event("Browser.downloadProgress", "", map[string]any{"guid": guid, "state": "inProgress", "receivedBytes": total / 2, "totalBytes": total}))
	switch {
	case el.size != 0:
		// The driver cancels it.
	case el.cancel:
		*evs = append(*evs, event("Browser.downloadProgress", "", map[string]any{"guid": guid, "state": "canceled"}))
	default:
		if f.downloadDir != "" {
			if err := os.WriteFile(filepath.Join(f.downloadDir, guid), []byte(el.data), 0o600); err != nil {
				f.t.Error(err)
			}
		}
		*evs = append(*evs, event("Browser.downloadProgress", "", map[string]any{"guid": guid, "state": "completed", "receivedBytes": total, "totalBytes": total}))
	}
}

// load is a navigation the page starts, as a link does.
func (f *fakeChrome) load(pg *fakePage, session, url string, evs *[][]byte) {
	*evs = append(*evs, event("Page.frameStartedLoading", session, map[string]any{"frameId": pg.id}))
	f.goTo(pg, session, url, true, evs)
	*evs = append(*evs, event("Page.frameStoppedLoading", session, map[string]any{"frameId": pg.id}))
}

// callsOf lists the params of method's calls.
func (f *fakeChrome) callsOf(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, m := range f.calls {
		if m.Method == method {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			out = append(out, p)
		}
	}
	return out
}

// clicked lists the elements clicked so far.
func (f *fakeChrome) clicked() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.clicks...)
}

// el reads an element's value under the lock.
func (f *fakeChrome) elValue(url string, b int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.docs[url].els[b].value
}
