package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/paths"
	"icaro/internal/serial"
)

// fakeAPI is the slice of the daemon API the app uses.
type fakeAPI struct {
	ops       serial.Queue
	down      bool
	runs      map[string][]*apiclient.Run // by status
	previews  []apiclient.Preview
	workflows []*apiclient.Workflow
	usage     apiclient.UsageReport
	botFailed []apiclient.BotDelivery
	update    *apiclient.UpdateStatus // nil: the daemon has no update route
	botQuery  string                  // the last query for failed deliveries
	// waiting answers the query for waiting deliveries, and takeovers a
	// bot's takeover by its name (missing: the bot has no computer).
	waiting   []apiclient.BotDelivery
	takeovers map[string]*apiclient.Takeover
	fail      map[string]int // path prefix -> HTTP status
	calls     []string
	pings     int // health checks of the local daemon
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	t.Helper()
	f := &fakeAPI{ops: serial.New(), runs: map[string][]*apiclient.Run{}, fail: map[string]int{}, usage: apiclient.UsageReport{Timezone: "UTC"}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) set(fn func(f *fakeAPI)) { f.ops.Do(func() { fn(f) }) }

func (f *fakeAPI) called() (calls []string) {
	f.ops.Do(func() { calls = append([]string(nil), f.calls...) })
	return calls
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.ops.Do(func() { f.serve(w, r) })
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	for prefix, code := range f.fail {
		if strings.HasPrefix(r.Method+" "+r.URL.Path, prefix) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "injected " + prefix})
			return
		}
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch p := r.URL.Path; {
	case p == "/healthz":
		reply(map[string]string{"status": "ok"})
	case r.Method == http.MethodGet && p == "/api/v1/runs":
		reply(map[string]any{"runs": f.runs[r.URL.Query().Get("status")]})
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/cancel"):
		reply(apiclient.Run{ID: strings.Split(p, "/")[4], Status: apiclient.RunCancelled})
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/workflows/") && strings.HasSuffix(p, "/runs"):
		reply(apiclient.Run{ID: "r-new", Workflow: strings.Split(p, "/")[4], Status: apiclient.RunQueued})
	case p == "/api/v1/previews":
		reply(map[string]any{"previews": f.previews})
	case p == "/api/v1/workflows":
		reply(map[string]any{"workflows": f.workflows})
	case p == "/api/v1/usage":
		reply(f.usage)
	case r.Method == http.MethodGet && p == "/api/v1/bot-deliveries" && r.URL.Query().Get("status") == apiclient.DeliveryWaiting:
		reply(map[string]any{"deliveries": f.waiting})
	case r.Method == http.MethodGet && p == "/api/v1/bot-deliveries":
		f.botQuery = r.URL.RawQuery
		reply(map[string]any{"deliveries": f.botFailed})
	case f.update != nil && r.Method == http.MethodGet && p == "/api/v1/update":
		reply(f.update)
	case f.update != nil && r.Method == http.MethodPost && p == "/api/v1/update/install":
		w.WriteHeader(http.StatusAccepted)
		reply(f.update)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/bots/") && strings.HasSuffix(p, "/computer/takeover"):
		t, ok := f.takeovers[strings.Split(p, "/")[4]]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			reply(map[string]string{"error": "bot has no computer"})
			return
		}
		reply(map[string]any{"takeover": t})
	case r.Method == http.MethodPost && p == "/api/v1/ui/link":
		reply(map[string]any{"url": "http://127.0.0.1:8787/ui/?token=one-time"})
	default:
		http.NotFound(w, r)
	}
}

// remoteDaemon reaches the fake as a TCP daemon.
func remoteDaemon(srv *httptest.Server) *Daemon {
	return &Daemon{Client: apiclient.New(srv.URL, "t"), Remote: true}
}

// localDaemon reaches the fake as the local daemon, with its health
// check and start replaced.
type starter struct {
	ops   serial.Queue
	calls [][]string
	err   error
	up    func() // brings the fake daemon up
}

func newStarter() *starter { return &starter{ops: serial.New()} }

func (s *starter) start(_ context.Context, _ paths.Layout, exe string, args []string, _ time.Duration) (err error) {
	s.ops.Do(func() {
		s.calls = append(s.calls, append([]string{exe}, args...))
		if s.err == nil && s.up != nil {
			s.up()
		}
		err = s.err
	})
	return err
}

func (s *starter) count() (n int) {
	s.ops.Do(func() { n = len(s.calls) })
	return n
}

func localDaemon(f *fakeAPI, srv *httptest.Server, st *starter) *Daemon {
	return &Daemon{
		Client: apiclient.New(srv.URL, ""), icaro: "/opt/icaro/bin/icaro", args: []string{"--home", "/h"},
		start: st.start,
		ping: func(context.Context, paths.Layout) (err error) {
			f.ops.Do(func() {
				f.pings++
				if f.down {
					err = errors.New("dial unix icaro.sock: connect: no such file or directory")
				}
			})
			return err
		},
	}
}

// fakeUI records what the controller asks of the shell.
type fakeUI struct {
	ops     serial.Queue
	menus   [][]Item
	titles  []string
	notes   []Notification
	windows []string
	browser []string
	quit    int
}

func newFakeUI() *fakeUI { return &fakeUI{ops: serial.New()} }

func (u *fakeUI) SetMenu(items []Item, title string) {
	u.ops.Do(func() { u.menus, u.titles = append(u.menus, items), append(u.titles, title) })
}

func (u *fakeUI) Notify(n Notification) { u.ops.Do(func() { u.notes = append(u.notes, n) }) }

func (u *fakeUI) OpenWindow(url string) { u.ops.Do(func() { u.windows = append(u.windows, url) }) }

func (u *fakeUI) OpenBrowser(url string) { u.ops.Do(func() { u.browser = append(u.browser, url) }) }

func (u *fakeUI) Quit() { u.ops.Do(func() { u.quit++ }) }

// snapshot is a copy of what was recorded, to read without the queue.
func (u *fakeUI) snapshot() (s fakeUI) {
	u.ops.Do(func() {
		s = fakeUI{menus: append([][]Item(nil), u.menus...), titles: append([]string(nil), u.titles...),
			notes: append([]Notification(nil), u.notes...), windows: append([]string(nil), u.windows...),
			browser: append([]string(nil), u.browser...), quit: u.quit}
	})
	return s
}

func (u *fakeUI) lastMenu() (items []Item) {
	u.ops.Do(func() {
		if len(u.menus) > 0 {
			items = u.menus[len(u.menus)-1]
		}
	})
	return items
}

// labels flattens a menu for assertions.
func labels(items []Item) string {
	var out []string
	for _, it := range items {
		switch {
		case it.Separator:
			out = append(out, "---")
		case len(it.Children) > 0:
			out = append(out, it.Label+"{"+labels(it.Children)+"}")
		default:
			out = append(out, it.Label)
		}
	}
	return strings.Join(out, "; ")
}

// find returns the item with a label, searching submenus.
func find(items []Item, label string) (Item, bool) {
	for _, it := range items {
		if it.Label == label {
			return it, true
		}
		if c, ok := find(it.Children, label); ok {
			return c, true
		}
	}
	return Item{}, false
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
