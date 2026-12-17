package computer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/computer/cdp"
)

// fakeChrome is the browser behind a computer's bridge, for the driver.
// It answers the CDP methods the tools send from a small model of tabs
// and documents, and lets a test fail or hang a method, see what was
// sent, send events and cut the connection.
type fakeChrome struct {
	t       *testing.T
	mu      sync.Mutex
	wmu     sync.Mutex
	conn    net.Conn
	n       int
	pages   map[string]*fakePage // by target id
	sess    map[string]string    // session id -> target id
	docs    map[string]*fakeDoc  // by URL
	calls   []cdp.Message
	fail    map[string]string // method -> error message
	hang    map[string]bool   // method -> held until released
	held    []cdp.Message
	dials   int
	dialErr error
	// down refuses that many commands as the supervisor does while no
	// browser runs.
	down int
	// dialog is a JavaScript dialog open; the page's answers wait for it
	// in blocked.
	dialog  bool
	blocked [][]byte
	focused int64
	// noise is how many title changes, each a store write for the
	// driver, go before the events an input causes, so the driver is
	// still reading them when the input's answer arrives.
	noise int
	// viewW is the viewport's width, 1280 when 0.
	viewW int
	// downloadDir is the host directory downloads are written to; empty
	// writes none.
	downloadDir string
	guids       int
	// uploadDir is the host directory /computer/uploads is; uploads are
	// the files DOM.setFileInputFiles gave, as read from it.
	uploadDir string
	uploads   []fakeUpload
	// clicks are the elements left-button releases hit.
	clicks []int64
}

type fakePage struct {
	id      string
	history []string
	idx     int
}

func (p *fakePage) url() string { return p.history[p.idx] }

// fakeDoc is a document: its title, child frames, accessibility nodes
// per frame ("" for the top one; a child frame without nodes is out of
// reach), element boxes and attributes.
type fakeDoc struct {
	title  string
	frames []frameRef
	nodes  map[string][]axNode
	boxes  map[int64][]float64
	attrs  map[int64][]string
	// els are the elements the acting tools reach, and onTop the ones over
	// others, in hit order.
	els   map[int64]*fakeEl
	onTop []int64
}

func newFakeChrome(t *testing.T) *fakeChrome {
	return &fakeChrome{t: t, pages: map[string]*fakePage{}, sess: map[string]string{}, docs: map[string]*fakeDoc{},
		fail: map[string]string{}, hang: map[string]bool{}}
}

// dial is BrowserOptions.Dial: a new connection to the same browser.
func (f *fakeChrome) dial(context.Context, Owner) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	a, b := net.Pipe()
	f.conn = b
	go f.serve(b)
	return a, nil
}

func (f *fakeChrome) serve(conn net.Conn) {
	for {
		raw, err := cdp.ReadFrame(conn)
		if err != nil {
			return
		}
		var m cdp.Message
		if err := json.Unmarshal(raw, &m); err != nil {
			return
		}
		for _, out := range f.handle(m) {
			f.wmu.Lock()
			err := cdp.WriteFrame(conn, out)
			f.wmu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

func (f *fakeChrome) dialCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

// setFail and setHang set faults: fail answers method with an error,
// hang never answers it.
func (f *fakeChrome) setFail(method, msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if msg == "" {
		delete(f.fail, method)
	} else {
		f.fail[method] = msg
	}
}

func (f *fakeChrome) setHang(method string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hang[method] = on
}

func (f *fakeChrome) doc(url string, d *fakeDoc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.docs[url] = d
}

// calledN counts the calls of method.
func (f *fakeChrome) calledN(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.calls {
		if m.Method == method {
			n++
		}
	}
	return n
}

// lastCall is the params of method's last call.
func (f *fakeChrome) lastCall(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == method {
			var p map[string]any
			_ = json.Unmarshal(f.calls[i].Params, &p)
			return p
		}
	}
	return nil
}

// await waits until method was called n times.
func (f *fakeChrome) await(method string, n int) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.calledN(method) < n {
		if time.Now().After(deadline) {
			f.t.Fatalf("%s was not called %d times", method, n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// targets lists the live target ids.
func (f *fakeChrome) targets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id := range f.pages {
		out = append(out, id)
	}
	return out
}

// restart forgets every tab, as a new browser.
func (f *fakeChrome) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages, f.sess = map[string]*fakePage{}, map[string]string{}
}

// cut closes the connection from the browser's side.
func (f *fakeChrome) cut() {
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	_ = c.Close()
}

// emit sends an event on session ("" for the browser).
func (f *fakeChrome) emit(method, session string, params any) {
	f.t.Helper()
	raw, _ := json.Marshal(params)
	frame, _ := json.Marshal(cdp.Message{Method: method, SessionID: session, Params: raw})
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	f.wmu.Lock()
	defer f.wmu.Unlock()
	if err := cdp.WriteFrame(c, frame); err != nil {
		f.t.Errorf("emit %s: %v", method, err)
	}
}

func event(method, session string, params any) []byte {
	raw, _ := json.Marshal(params)
	b, _ := json.Marshal(cdp.Message{Method: method, SessionID: session, Params: raw})
	return b
}

type fakeErr string

// handle answers one command: the events it causes, then its response.
func (f *fakeChrome) handle(m cdp.Message) [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, m)
	if f.hang[m.Method] {
		f.held = append(f.held, m)
		return nil
	}
	return f.reply(m)
}

// release stops holding method and answers its held calls.
func (f *fakeChrome) release(method string) {
	f.mu.Lock()
	f.hang[method] = false
	var out [][]byte
	kept := f.held[:0]
	for _, m := range f.held {
		if m.Method == method {
			out = append(out, f.reply(m)...)
		} else {
			kept = append(kept, m)
		}
	}
	f.held = kept
	c := f.conn
	f.mu.Unlock()
	f.wmu.Lock()
	defer f.wmu.Unlock()
	for _, b := range out {
		if cdp.WriteFrame(c, b) != nil {
			return
		}
	}
}

// reply answers m; f.mu is held.
func (f *fakeChrome) reply(m cdp.Message) [][]byte {
	if f.down > 0 {
		f.down--
		b, _ := json.Marshal(cdp.Message{ID: m.ID, Error: &cdp.Error{Code: cdp.CodeBrowserDown, Message: "the browser is not running"}})
		return [][]byte{b}
	}
	if msg := f.fail[m.Method]; msg != "" {
		return [][]byte{response(m.ID, nil, fakeErr(msg))}
	}
	var p struct {
		URL           string `json:"url"`
		TargetID      string `json:"targetId"`
		FrameID       string `json:"frameId"`
		BackendNodeID int64  `json:"backendNodeId"`
		EntryID       int    `json:"entryId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var evs [][]byte
	res, err := f.answer(m, p.URL, p.TargetID, p.FrameID, p.BackendNodeID, p.EntryID, &evs)
	if f.dialog && pageBlocking[m.Method] {
		// The input opened a dialog, which holds its answer.
		f.blocked = append(f.blocked, response(m.ID, res, err))
		return evs
	}
	return append(evs, response(m.ID, res, err))
}

func response(id int64, res any, err error) []byte {
	m := cdp.Message{ID: id}
	if err != nil {
		m.Error = &cdp.Error{Code: -32000, Message: err.Error()}
	} else {
		if res == nil {
			res = map[string]any{}
		}
		m.Result, _ = json.Marshal(res)
	}
	b, _ := json.Marshal(m)
	return b
}

func (e fakeErr) Error() string { return string(e) }

func (f *fakeChrome) info(pg *fakePage) map[string]any {
	return map[string]any{"targetId": pg.id, "type": "page", "url": pg.url(), "title": f.docOf(pg).title}
}

func (f *fakeChrome) docOf(pg *fakePage) *fakeDoc {
	if d := f.docs[pg.url()]; d != nil {
		return d
	}
	if d := f.docs[strings.SplitN(pg.url(), "#", 2)[0]]; d != nil {
		return d
	}
	return &fakeDoc{}
}

// goTo moves pg to url as a navigation from session does; a push adds a
// history entry, and a move to a fragment of the same document stays in
// it.
func (f *fakeChrome) goTo(pg *fakePage, session, url string, push bool, evs *[][]byte) {
	before := pg.url()
	if push {
		pg.history = append(pg.history[:pg.idx+1], url)
		pg.idx++
	}
	if b, _, ok := strings.Cut(url, "#"); push && ok && b == strings.SplitN(before, "#", 2)[0] && session != "" {
		*evs = append(*evs, event("Page.navigatedWithinDocument", session, map[string]any{"frameId": pg.id, "url": url}))
	} else if session != "" {
		*evs = append(*evs, event("Page.frameNavigated", session, map[string]any{"frame": map[string]any{"id": pg.id, "url": url}}))
	}
	*evs = append(*evs, event("Target.targetInfoChanged", "", map[string]any{"targetInfo": f.info(pg)}))
}

func (f *fakeChrome) answer(m cdp.Message, url, target, frame string, backend int64, entry int, evs *[][]byte) (any, error) {
	pg := f.pages[f.sess[m.SessionID]]
	if m.SessionID != "" && pg == nil {
		return nil, fakeErr("Session with given id not found.")
	}
	switch m.Method {
	case "Target.setDiscoverTargets", "Page.enable", "DOM.enable", "Accessibility.enable", "Browser.setDownloadBehavior",
		"Page.setInterceptFileChooserDialog":
		return nil, nil
	case "Target.activateTarget":
		if f.pages[target] == nil {
			return nil, fakeErr("No target with given id found")
		}
		return nil, nil
	case "Browser.cancelDownload":
		var p struct{ GUID string }
		_ = json.Unmarshal(m.Params, &p)
		*evs = append(*evs, event("Browser.downloadProgress", "", map[string]any{"guid": p.GUID, "state": "canceled"}))
		return nil, nil
	case "Target.getTargets":
		infos := []any{map[string]any{"targetId": "SW", "type": "service_worker", "url": "https://shop.test/sw.js"}}
		for _, p := range f.pages {
			infos = append(infos, f.info(p))
		}
		return map[string]any{"targetInfos": infos}, nil
	case "Target.createTarget":
		f.n++
		id := "T" + strconv.Itoa(f.n)
		f.pages[id] = &fakePage{id: id, history: []string{url}}
		*evs = append(*evs, event("Target.targetCreated", "", map[string]any{"targetInfo": f.info(f.pages[id])}))
		return map[string]any{"targetId": id}, nil
	case "Target.attachToTarget":
		tp := f.pages[target]
		if tp == nil {
			return nil, fakeErr("No target with given id found")
		}
		f.n++
		s := "S" + strconv.Itoa(f.n)
		f.sess[s] = target
		*evs = append(*evs, event("Target.attachedToTarget", "", map[string]any{"sessionId": s, "targetInfo": f.info(tp)}))
		return map[string]any{"sessionId": s}, nil
	case "Target.getTargetInfo":
		tp := f.pages[target]
		if tp == nil {
			return nil, fakeErr("No target with given id found")
		}
		return map[string]any{"targetInfo": f.info(tp)}, nil
	case "Target.closeTarget":
		if f.pages[target] == nil {
			return nil, fakeErr("No target with given id found")
		}
		delete(f.pages, target)
		*evs = append(*evs, event("Target.targetDestroyed", "", map[string]any{"targetId": target}))
		return map[string]any{"success": true}, nil
	case "Page.navigate":
		f.goTo(pg, m.SessionID, url, true, evs)
		if strings.Contains(url, "down.test") {
			return map[string]any{"frameId": pg.id, "errorText": "net::ERR_NAME_NOT_RESOLVED"}, nil
		}
		return map[string]any{"frameId": pg.id}, nil
	case "Page.reload":
		f.goTo(pg, m.SessionID, pg.url(), false, evs)
		return nil, nil
	case "Page.getNavigationHistory":
		var entries []any
		for i, u := range pg.history {
			entries = append(entries, map[string]any{"id": i + 1, "url": u})
		}
		return map[string]any{"currentIndex": pg.idx, "entries": entries}, nil
	case "Page.navigateToHistoryEntry":
		pg.idx = entry - 1
		*evs = append(*evs, event("Page.frameNavigated", m.SessionID, map[string]any{"frame": map[string]any{"id": pg.id, "url": pg.url()}}))
		return nil, nil
	case "Page.getFrameTree":
		var kids []any
		for _, c := range f.docOf(pg).frames {
			kids = append(kids, map[string]any{"frame": map[string]any{"id": c.id, "url": c.url, "parentId": pg.id}})
		}
		return map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": pg.id, "url": pg.url()}, "childFrames": kids}}, nil
	case "Page.createIsolatedWorld":
		return map[string]any{"executionContextId": 42}, nil
	case "Runtime.callFunctionOn":
		return f.call(m, pg)
	case "Accessibility.getFullAXTree":
		nodes, ok := f.docOf(pg).nodes[frame]
		if !ok && frame != "" {
			return nil, fakeErr("Frame with the given frameId is not found.")
		}
		if nodes == nil {
			nodes = []axNode{{NodeID: "1", Role: str("RootWebArea")}}
		}
		return map[string]any{"nodes": nodes}, nil
	case "DOM.describeNode":
		var o struct {
			ObjectID string `json:"objectId"`
		}
		_ = json.Unmarshal(m.Params, &o)
		if o.ObjectID != "" {
			backend = objBackend(o.ObjectID)
		}
		return map[string]any{"node": map[string]any{"backendNodeId": backend, "attributes": f.docOf(pg).attrs[backend]}}, nil
	case "Page.getLayoutMetrics":
		w := 1280
		if f.viewW != 0 {
			w = f.viewW
		}
		return map[string]any{"cssLayoutViewport": map[string]any{"clientWidth": w, "clientHeight": 800, "pageX": 0, "pageY": 50}}, nil
	case "DOM.getBoxModel", "DOM.scrollIntoViewIfNeeded":
		q, ok := f.docOf(pg).boxes[backend]
		if !ok {
			return nil, fakeErr("Could not compute box model.")
		}
		return map[string]any{"model": map[string]any{"border": q}}, nil
	case "Page.captureScreenshot":
		var p struct {
			Clip map[string]float64 `json:"clip"`
		}
		_ = json.Unmarshal(m.Params, &p)
		clip, _ := json.Marshal(p.Clip)
		return map[string]any{"data": base64.StdEncoding.EncodeToString(append([]byte("png:"), clip...))}, nil
	}
	if res, err, ok := f.input(m, pg, backend, evs); ok {
		return res, err
	}
	return nil, fakeErr("'" + m.Method + "' wasn't found")
}

// Helpers for accessibility nodes.

func str(s string) *axValue {
	raw, _ := json.Marshal(s)
	return &axValue{Type: "string", Value: raw}
}

func prop(name string, v any) axProperty {
	raw, _ := json.Marshal(v)
	return axProperty{Name: name, Value: axValue{Type: "boolean", Value: raw}}
}

// node is an accessibility node with a role, a name and a DOM node.
func node(id, parent, role, name string, backend int64, kids ...string) axNode {
	return axNode{NodeID: id, ParentID: parent, Role: str(role), Name: str(name), BackendID: backend, ChildIDs: kids}
}

// quad is a border quad for a box.
func quad(x0, y0, x1, y1 float64) []float64 { return []float64{x0, y0, x1, y0, x1, y1, x0, y1} }

var errFake = errors.New("fake failure")
