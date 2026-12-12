package computer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/mcp"
	"icaro/internal/origin"
)

// fakeCallers resolves every request to one caller.
type fakeCallers struct {
	c   Caller
	err error
	has bool
}

func (f *fakeCallers) BrowserCaller(context.Context, string) (bot, thread, delivery string, err error) {
	return f.c.Bot, f.c.Thread, f.c.Delivery, f.err
}

func (f *fakeCallers) HasComputer(context.Context) bool { return f.has }

func call(t *testing.T, cl *mcp.Client, name string, args any) (*mcp.ToolResult, string) {
	t.Helper()
	res, err := cl.CallTool(context.Background(), name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var text []string
	for _, c := range res.Content {
		text = append(text, c.Text)
	}
	return res, strings.Join(text, "\n")
}

// unwrap returns the envelope's source and body.
func unwrap(t *testing.T, s string) (source, body string) {
	t.Helper()
	_, rest, ok := strings.Cut(s, "<"+origin.Tag+` source="`)
	if !ok {
		t.Fatalf("not wrapped: %s", s)
	}
	source, rest, _ = strings.Cut(rest, "\">\n")
	body, _, _ = strings.Cut(rest, "\n</"+origin.Tag+">")
	return source, body
}

func TestBrowserTools(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	callers := &fakeCallers{c: be.c}
	srv := mcp.NewServer("icaro", "test", "")
	RegisterBrowserTools(srv, be.b, callers)
	cl := mcp.InProcess(srv, mcp.Caller{})
	all := []string{ToolBrowserClose, ToolBrowserNavigate, ToolBrowserOpen, ToolBrowserScreenshot, ToolBrowserSnapshot, ToolBrowserTabs, ToolBrowserWait}

	// Only a bot with a computer is served the tools.
	if tools, err := cl.ListTools(ctx); err != nil || len(tools) != 0 {
		t.Fatalf("without a computer: %+v %v", tools, err)
	}
	callers.has = true
	tools, err := cl.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
		if tl.Annotations == nil || tl.Annotations.OpenWorldHint == nil || len(tl.InputSchema) == 0 || !json.Valid(tl.InputSchema) {
			t.Errorf("%s: annotations or schema %+v", tl.Name, tl)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, all) {
		t.Fatalf("tools %v", names)
	}

	res, text := call(t, cl, ToolBrowserOpen, map[string]any{"url": shopURL})
	source, body := unwrap(t, text)
	var opened ActionResult
	if res.IsError || source != "browser:https://shop.test" || json.Unmarshal([]byte(body), &opened) != nil || opened.Tab == "" {
		t.Fatalf("open %s", text)
	}
	if strings.Contains(text, testSecret) || !strings.Contains(opened.Title, "***") || strings.Contains(text, "token=abc") {
		t.Fatalf("open result not redacted: %s", text)
	}
	tab := opened.Tab

	_, text = call(t, cl, ToolBrowserTabs, nil)
	if source, body := unwrap(t, text); source != "browser" || !strings.Contains(body, `"tab": "`+tab+`"`) || strings.Contains(body, testSecret) {
		t.Fatalf("tabs %s", text)
	}
	_, text = call(t, cl, ToolBrowserSnapshot, map[string]any{"tab": tab})
	if source, body := unwrap(t, text); source != "browser:https://shop.test" || !strings.HasPrefix(body, "page https://shop.test/?token=[redacted]") {
		t.Fatalf("snapshot %s", text)
	}
	res, text = call(t, cl, ToolBrowserScreenshot, map[string]any{"tab": tab, "ref": "@1:0:12"})
	if len(res.Content) != 2 || res.Content[1].Type != "image" || res.Content[1].MimeType != "image/png" || res.Content[1].Data == "" ||
		!strings.Contains(text, "A screenshot of https://shop.test/?token=[redacted]") {
		t.Fatalf("screenshot %+v", res)
	}
	_, text = call(t, cl, ToolBrowserWait, map[string]any{"tab": tab, "text": "welcome", "timeout": 2})
	if source, _ := unwrap(t, text); source != "browser:https://shop.test" {
		t.Fatalf("wait %s", text)
	}
	_, text = call(t, cl, ToolBrowserWait, map[string]any{"tab": tab, "url": "shop.test"})
	if !strings.Contains(text, `"tab": "`+tab+`"`) {
		t.Fatalf("wait with the default timeout %s", text)
	}
	_, text = call(t, cl, ToolBrowserNavigate, map[string]any{"tab": tab, "url": "https://shop.test/next"})
	if source, body := unwrap(t, text); source != "browser:https://shop.test" || !strings.Contains(body, `"document_changed": true`) {
		t.Fatalf("navigate %s", text)
	}
	_, text = call(t, cl, ToolBrowserClose, map[string]any{"tab": tab})
	if text != "closed tab "+tab {
		t.Fatalf("close %s", text)
	}

	// Errors are tool errors, and are logged.
	for name, args := range map[string]any{
		ToolBrowserOpen:       map[string]any{"url": "file:///etc/passwd"},
		ToolBrowserNavigate:   map[string]any{"tab": tab, "url": "https://shop.test/"},
		ToolBrowserSnapshot:   map[string]any{"tab": tab},
		ToolBrowserScreenshot: map[string]any{"tab": tab},
		ToolBrowserWait:       map[string]any{"tab": tab, "text": "x", "url": "y"},
		ToolBrowserClose:      map[string]any{"tab": tab},
	} {
		if res, text := call(t, cl, name, args); !res.IsError || text == "" {
			t.Errorf("%s: %+v", name, res)
		}
	}
	for _, name := range all {
		if res, text := call(t, cl, name, map[string]any{"bogus": 1}); !res.IsError || !strings.Contains(text, "bogus") {
			t.Errorf("%s with a bad argument: %s", name, text)
		}
	}
	callers.err = errors.New("not in a turn")
	if res, text := call(t, cl, ToolBrowserTabs, nil); !res.IsError || text != "not in a turn" {
		t.Fatalf("no caller: %s", text)
	}
	callers.err = nil
	c, _ := be.m.Get(ctx, be.owner)
	if _, err := be.st.TakeControl(ctx, c.ID, "pat", be.clk.now()); err != nil {
		t.Fatal(err)
	}
	if res, text := call(t, cl, ToolBrowserTabs, nil); !res.IsError || !strings.Contains(text, "person_has_control") {
		t.Fatalf("held: %s", text)
	}

	// The browser log: one redacted line per call, private to the daemon.
	path := be.lay.BotBrowserLog(be.owner.ID)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log %v %v", fi, err)
	}
	f, err := os.Open(path) //nolint:gosec // the test's own temp dir
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	raw, _ := os.ReadFile(path) //nolint:gosec // the test's own temp dir
	if strings.Contains(string(raw), testSecret) || strings.Contains(string(raw), "token=abc") {
		t.Fatalf("log not redacted:\n%s", raw)
	}
	var lines []LogLine
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l LogLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		lines = append(lines, l)
	}
	if len(lines) != 15 {
		t.Fatalf("%d log lines:\n%s", len(lines), raw)
	}
	first := lines[0]
	if first.Tool != ToolBrowserOpen || first.Tab != tab || first.Origin != "https://shop.test" || first.Outcome != "ok" ||
		first.Delivery != "d_1" || first.Thread != "th_a" || !first.Time.Equal(be.clk.now()) {
		t.Fatalf("first line %+v", first)
	}
	if last := lines[len(lines)-1]; last.Tool != ToolBrowserTabs || !strings.HasPrefix(last.Outcome, "error: held") {
		t.Fatalf("last line %+v", last)
	}
}

func TestBrowserLogFailures(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	// A bad bot id writes nowhere.
	be.b.record(ctx, Caller{Bot: "../x"}, LogLine{Tool: ToolBrowserTabs, Outcome: "ok"})
	if _, err := os.Stat(filepath.Join(be.lay.Root, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrote outside: %v", err)
	}
	// A log that cannot be written is logged, never fatal.
	if err := os.MkdirAll(filepath.Dir(be.lay.Bot("b_file")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(be.lay.Bot("b_file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	be.b.record(ctx, Caller{Bot: "b_file"}, LogLine{Tool: ToolBrowserTabs, Outcome: "ok"})
	if err := os.MkdirAll(be.lay.BotBrowserLog("b_dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	be.b.record(ctx, Caller{Bot: "b_dir"}, LogLine{Tool: ToolBrowserTabs, Outcome: "ok"})
	if outcome(nil) != "ok" || outcome(errFake) != "error: fake failure" {
		t.Fatal("outcome")
	}
}

func TestBrowserQueue(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	tab := be.open(be.c, shopURL).Tab
	// Ops on one tab run one at a time, in order; a close answers what
	// still waits behind it.
	be.fc.setHang("Accessibility.getFullAXTree", true)
	first := make(chan error, 1)
	go func() { _, _, err := be.b.Snapshot(ctx, be.c, tab); first <- err }()
	be.fc.await("Accessibility.getFullAXTree", 1)
	closed := make(chan error, 1)
	go func() { closed <- be.b.Close(ctx, be.c, tab) }()
	time.Sleep(20 * time.Millisecond)
	behind := make(chan error, 1)
	go func() { _, _, err := be.b.Snapshot(ctx, be.c, tab); behind <- err }()
	time.Sleep(20 * time.Millisecond)
	if n := be.fc.calledN("Target.closeTarget"); n != 0 {
		t.Fatal("the close ran beside the snapshot")
	}
	be.fc.release("Accessibility.getFullAXTree")
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := <-behind; !errors.Is(err, ErrNoTab) {
		t.Fatalf("behind a close: %v", err)
	}
}

func TestBrowserChallenge(t *testing.T) {
	be := newBrowserEnv(t)
	be.fc.doc("https://login.test/", &fakeDoc{title: "Sign in", frames: []frameRef{{id: "C1", url: "https://challenges.cloudflare.com/cdn-cgi/x"}},
		nodes: map[string][]axNode{"C1": {node("1", "", "RootWebArea", "", 1, "2"), node("2", "1", "checkbox", "Verify you are human", 9)}}})
	tab := be.open(be.c, "https://login.test/").Tab
	if text := be.snapshot(tab); !strings.Contains(text, "challenge: needs-person (never solve it: ask a person with browser_handoff)") ||
		!strings.Contains(text, `@1:1:9 checkbox "Verify you are human"`) {
		t.Fatalf("challenge:\n%s", text)
	}
	// Past the frame cap, frames are counted, not read.
	var frames []frameRef
	for i := range maxSnapshotFrames + 2 {
		frames = append(frames, frameRef{id: "F" + itoa(i), url: "https://ads.test/" + itoa(i)})
	}
	nodes := map[string][]axNode{}
	for _, f := range frames {
		nodes[f.id] = nil
	}
	be.fc.doc("https://busy.test/", &fakeDoc{frames: frames, nodes: nodes})
	busy := be.open(be.c, "https://busy.test/").Tab
	if text := be.snapshot(busy); !strings.Contains(text, "(3 frames not shown)") {
		t.Fatalf("frame cap:\n%s", text)
	}
}
