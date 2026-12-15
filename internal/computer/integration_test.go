//go:build integration

package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/computer/cdp"
	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/mcp"
	"icaro/internal/paths"
	"icaro/internal/store"
)

// TestComputerLifecycleDocker starts a bot's computer for real: its
// internal network, its proxy in computer mode and the computer, under
// the profile's runtime (ICARO_TEST_RUNTIME, else runc). It drives the
// browser over the bridge, re-attaches after a daemon restart, stops and
// resets the computer, and leaves no container or network behind. It
// needs ICARO_TEST_COMPUTER_IMAGE (make image-computer).
func TestComputerLifecycleDocker(t *testing.T) {
	image := os.Getenv("ICARO_TEST_COMPUTER_IMAGE")
	if image == "" {
		t.Skip("set ICARO_TEST_COMPUTER_IMAGE (make image-computer)")
	}
	rt := os.Getenv("ICARO_TEST_RUNTIME")
	if rt == "" {
		rt = "runc"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	eng, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	bot := &store.BotRow{Name: "scout", Profile: "claude", Computer: "web"}
	if err := st.CreateBot(ctx, bot); err != nil {
		t.Fatal(err)
	}
	owner := Bot(bot.ID)

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	ns := hex.EncodeToString(suffix)
	dc := &container.DockerComputers{Engine: eng, HelperBinary: staticIcaro(t), Namespace: ns, Log: slog.Default()}
	t.Cleanup(func() { _ = dc.Sweep(context.Background(), nil) })
	cfg := &config.Config{
		Limits: config.Limits{MemoryMB: 2048, CPUs: 1, Pids: 1024},
		Computers: config.ComputersConfig{MaxActive: 1, IdleTimeout: time.Hour, Image: image,
			Profiles: map[string]config.ComputerProfile{"web": {Runtime: rt, Resolution: "1280x800", ShmMB: 1024}}},
	}
	layout := paths.Layout{Root: t.TempDir()}
	newManager := func() *Manager {
		return New(Options{Store: st, Config: cfg, Layout: layout, Runtime: dc, Log: slog.Default(),
			PickRuntime: func(ctx context.Context, configured string) (string, error) {
				return container.ComputerRuntime(ctx, eng, configured, false)
			}})
	}
	run := func(m *Manager) (stop func()) {
		rctx, rcancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { _ = m.Run(rctx); close(done) }()
		<-m.started
		return func() { rcancel(); <-done }
	}

	m := newManager()
	stopRun := run(m)
	c, err := m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != store.ComputerRunning || c.Runtime != rt || c.Image == "" || c.Image == image {
		t.Fatalf("computer %+v", c)
	}
	row, err := st.GetComputer(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The computer joins its own network only, and the proxy waits on it.
	if nets := dockerOut(t, "inspect", "-f", "{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}", row.ContainerID); strings.TrimSpace(nets) != row.Network {
		t.Errorf("computer networks %q, want only %s", nets, row.Network)
	}
	if internal := dockerOut(t, "network", "inspect", "-f", "{{.Internal}}", row.Network); strings.TrimSpace(internal) != "true" {
		t.Errorf("network %s is not internal", row.Network)
	}
	browserVersion(t, ctx, m, owner)
	browserTools(t, ctx, m, st, owner)

	// A restart keeps a computer that still runs under its bot's profile.
	stopRun()
	m = newManager()
	stopRun = run(m)
	defer func() { stopRun() }()
	if got, err := m.Ensure(ctx, owner); err != nil || got.ID != c.ID {
		t.Fatalf("after restart: %+v, %v", got, err)
	}
	if again, _ := st.GetComputer(ctx, c.ID); again.ContainerID != row.ContainerID {
		t.Fatalf("restarted the computer: %s, was %s", again.ContainerID, row.ContainerID)
	}
	browserVersion(t, ctx, m, owner)
	desktopGreeting(t, ctx, m, owner)

	if err := m.Stop(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if out := dockerOut(t, "ps", "-aq", "--filter", "label="+container.LabelComputer+"="+ns+"/"+c.ID); strings.TrimSpace(out) != "" {
		t.Fatalf("containers left after stop: %s", out)
	}
	browser, _, _ := m.Dirs(owner)
	if _, err := os.Stat(filepath.Join(browser, "Default")); err != nil {
		t.Fatalf("the browser profile was not kept: %v", err)
	}
	if err := m.Reset(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(browser); !os.IsNotExist(err) {
		t.Fatalf("the browser profile was not wiped: %v", err)
	}
	if out := dockerOut(t, "network", "ls", "-q", "--filter", "label="+container.LabelComputerNS+"="+ns); strings.TrimSpace(out) != "" {
		t.Fatalf("networks left: %s", out)
	}
}

// browserVersion asks the computer's browser its version over the
// bridge, waiting for it to start.
func browserVersion(t *testing.T, ctx context.Context, m *Manager, owner Owner) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		err := tryVersion(ctx, m, owner)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Browser.getVersion: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// desktopGreeting reads x11vnc's protocol version through the desktop
// relay (ADR 0056), waiting for it to listen.
func desktopGreeting(t *testing.T, ctx context.Context, m *Manager, owner Owner) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		got, err := tryGreeting(ctx, m, owner)
		if err == nil && got == "RFB 003.008\n" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("desktop greeting %q: %v", got, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func tryGreeting(ctx context.Context, m *Manager, owner Owner) (string, error) {
	toRelay, viewerOut := io.Pipe()
	viewerIn, fromRelay := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := m.Desktop(ctx, owner, toRelay, fromRelay)
		_ = fromRelay.CloseWithError(io.EOF)
		done <- err
	}()
	buf := make([]byte, 12)
	_, err := io.ReadFull(viewerIn, buf)
	_ = viewerOut.Close()
	_ = viewerIn.Close()
	if derr := <-done; err == nil && derr != nil {
		err = derr
	}
	return string(buf), err
}

func tryVersion(ctx context.Context, m *Manager, owner Owner) error {
	toBridge, clientOut := io.Pipe()
	clientIn, fromBridge := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := m.Bridge(ctx, owner, toBridge, fromBridge)
		_ = fromBridge.CloseWithError(io.EOF)
		done <- err
	}()
	c := cdp.NewClient(struct {
		io.Reader
		io.WriteCloser
	}{clientIn, clientOut})
	go func() {
		for range c.Events() {
		}
	}()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var v struct{ Product string }
	err := c.Call(cctx, "", "Browser.getVersion", nil, &v)
	_ = c.Close()
	if berr := <-done; err == nil && berr != nil {
		err = berr
	}
	if err == nil && !strings.Contains(v.Product, "Chrom") {
		err = io.ErrUnexpectedEOF
	}
	return err
}

func staticIcaro(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	out := filepath.Join(t.TempDir(), "icaro")
	cmd := exec.Command("go", "build", "-o", out, "./cmd/icaro") //nolint:gosec // the test builds this repository
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build icaro: %v\n%s", err, b)
	}
	return out
}

func dockerOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput() //nolint:gosec // the test's own containers
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// browserTools drives the real browser with the browser tools. The
// computer reaches no website, so a page shows the egress proxy's
// refusal.
func browserTools(t *testing.T, ctx context.Context, m *Manager, st *store.Store, owner Owner) {
	t.Helper()
	ws := &fakeWorkspaces{root: t.TempDir()}
	b := NewBrowsers(BrowserOptions{Computers: m, Store: st, Workspaces: ws, Log: slog.Default()})
	bctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = b.Run(bctx); close(done) }()
	<-b.started
	defer func() { cancel(); <-done }()
	c := Caller{Owner: Bot(owner.ID), Thread: "th_1", Delivery: "d_1"}
	start := time.Now()
	res, err := b.Open(ctx, c, "about:blank")
	if err != nil || res.URL != "about:blank" {
		t.Fatalf("open: %+v %v", res, err)
	}
	t.Logf("open took %s", time.Since(start))
	tab := res.Tab
	text, _, err := b.Snapshot(ctx, c, tab)
	if err != nil || !strings.HasPrefix(text, "page about:blank") || !strings.Contains(text, "rev 1") {
		t.Fatalf("snapshot of a blank page: %v\n%s", err, text)
	}
	res, err = b.Navigate(ctx, c, tab, Navigation{URL: "http://nowhere.invalid/"})
	if err != nil || !res.Changed {
		t.Fatalf("a refused page: %+v %v", res, err)
	}
	text, _, err = b.Snapshot(ctx, c, tab)
	if err != nil || !strings.Contains(text, "rev 2") || !strings.Contains(text, "is not in this profile's egress allowlist") {
		t.Fatalf("snapshot of the refusal: %v\n%s", err, text)
	}
	png, _, err := b.Screenshot(ctx, c, tab, "")
	if err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatalf("screenshot: %d bytes, %v", len(png), err)
	}
	if _, err := b.Wait(ctx, c, tab, Condition{Text: "nowhere.invalid", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("wait for the error text: %v", err)
	}
	if res, err := b.Navigate(ctx, c, tab, Navigation{Back: true}); err != nil || res.URL != "about:blank" {
		t.Fatalf("back: %+v %v", res, err)
	}
	actingTools(t, ctx, b, c, tab)
	fileTools(t, ctx, b, ws, c, tab)
	if err := b.Close(ctx, c, tab); err != nil {
		t.Fatal(err)
	}
	if tabs, err := b.Tabs(ctx, c); err != nil || len(tabs) != 0 {
		t.Fatalf("tabs after close: %+v %v", tabs, err)
	}
}

// actingForm is a page to act on: fields, a box, a list, a button that
// reports what was entered in the title, one under an overlay, and one
// that asks.
const actingForm = `<title>Form</title>
<input id=email aria-label=Email>
<input type=password aria-label=Password>
<input type=checkbox id=agree><label for=agree>Agree</label>
<select aria-label=Country><option value=br>Brazil</option><option value=pt>Portugal</option></select>
<button onclick="document.title='bought '+document.getElementById('email').value+' '+document.querySelector('select').value+' '+document.getElementById('agree').checked">Buy</button>
<div style="position:relative"><button>Under</button><div style="position:absolute;left:0;top:0;width:300px;height:100%;background:#eee"></div></div>
<button onclick="alert('Sure?')">Delete</button>
<div style="height:3000px"></div>`

// actingTools drives the acting tools on a page loaded from a data URL,
// which the tools themselves never open.
func actingTools(t *testing.T, ctx context.Context, b *Browsers, c Caller, tab string) {
	t.Helper()
	_, err := b.call(ctx, c, &browserOp{name: "load", tab: tab, acts: true, navigates: true, run: func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		_, _, err := x.navigate(ctx, "data:text/html,"+url.PathEscape(actingForm))
		return nil, err
	}}, time.Minute)
	if err != nil {
		t.Fatalf("load the form: %v", err)
	}
	text, _, err := b.Snapshot(ctx, c, tab)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{}
	for _, m := range regexp.MustCompile(`(@\d+:\d+:\d+) (\w+) "([^"]*)"`).FindAllStringSubmatch(text, -1) {
		refs[m[2]+" "+m[3]] = m[1]
	}
	ref := func(name string) string {
		t.Helper()
		r, ok := refs[name]
		if !ok {
			t.Fatalf("no %s in\n%s", name, text)
		}
		return r
	}
	if _, err := b.Type(ctx, c, tab, Typing{Ref: ref("textbox Email"), Text: "pat@example.com"}); err != nil {
		t.Fatalf("type: %v", err)
	}
	if _, err := b.Type(ctx, c, tab, Typing{Ref: ref("textbox Password"), Text: "x"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("password: %v", err)
	}
	if res, err := b.Check(ctx, c, tab, ref("checkbox Agree"), true); err != nil || res.Checked == nil || !*res.Checked {
		t.Fatalf("check: %+v %v", res, err)
	}
	if res, err := b.Select(ctx, c, tab, ref("combobox Country"), "Portugal"); err != nil || res.Selected != "Portugal" {
		t.Fatalf("select: %+v %v", res, err)
	}
	if _, err := b.Click(ctx, c, tab, Click{Ref: ref("button Under")}); !errors.Is(err, ErrNotActionable) || !strings.Contains(err.Error(), "covered") {
		t.Fatalf("covered: %v", err)
	}
	if res, err := b.Click(ctx, c, tab, Click{Ref: ref("button Buy")}); err != nil || res.Title != "bought pat@example.com pt true" || res.Changed {
		t.Fatalf("click: %+v %v", res, err)
	}
	if res, err := b.Click(ctx, c, tab, Click{Ref: ref("button Delete")}); err != nil || res.Dialog != `alert "Sure?"` {
		t.Fatalf("a click that asks: %+v %v", res, err)
	}
	if _, err := b.Dialog(ctx, c, tab, DialogAnswer{Accept: true}); err != nil {
		t.Fatalf("dialog: %v", err)
	}
	if _, err := b.Scroll(ctx, c, tab, Scroll{Direction: "down"}); err != nil {
		t.Fatalf("scroll: %v", err)
	}
	empty := ""
	out, _, err := b.Steps(ctx, c, tab, []Step{
		{Action: "type", Ref: ref("textbox Email"), Text: &empty},
		{Action: "press", Key: "Tab"},
		{Action: "hover", Ref: ref("button Buy")},
		{Action: "click", Ref: ref("button Buy")},
	}, func(StepOutcome) {})
	if err != nil || !strings.Contains(out, "step 4 click") || strings.Contains(out, "failed") || !strings.Contains(out, `"bought pt true"`) {
		t.Fatalf("steps: %v\n%s", err, out)
	}
}

// filesForm is a page with a download, a file input, and a hidden one a
// button opens; each input reports what it was given in the title.
const filesForm = `<title>Files</title>
<a download="report.txt" href="data:text/plain,hello%20report">Report</a>
<input type=file aria-label=Photo onchange="document.title='photo '+this.files[0].name+' '+this.files[0].size">
<input type=file multiple id=many style="display:none"
  onchange="Promise.all([...this.files].map(f => f.text())).then(t => document.title = 'many ' + t.join('+'))">
<button onclick="document.getElementById('many').click()">Attach</button>`

// loadHTML loads a page from a data URL, which the tools themselves never
// open, and returns its snapshot and its references by name.
func loadHTML(t *testing.T, ctx context.Context, b *Browsers, c Caller, tab, html string) (string, map[string]string) {
	t.Helper()
	_, err := b.call(ctx, c, &browserOp{name: "load", tab: tab, acts: true, navigates: true, run: func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		_, _, err := x.navigate(ctx, "data:text/html,"+url.PathEscape(html))
		return nil, err
	}}, time.Minute)
	if err != nil {
		t.Fatalf("load the page: %v", err)
	}
	text, _, err := b.Snapshot(ctx, c, tab)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{}
	for _, m := range regexp.MustCompile(`(@\d+:\d+:\d+) (\w+) "([^"]*)"`).FindAllStringSubmatch(text, -1) {
		refs[m[3]] = m[1]
	}
	return text, refs
}

// fileTools downloads a file into the workspace, uploads workspace files
// to a file input and to a file chooser a click opens, and takes a
// snapshot with an image.
func fileTools(t *testing.T, ctx context.Context, b *Browsers, ws *fakeWorkspaces, c Caller, tab string) {
	t.Helper()
	text, refs := loadHTML(t, ctx, b, c, tab, filesForm)
	for _, n := range []string{"Report", "Photo", "Attach"} {
		if refs[n] == "" {
			t.Fatalf("no %s in the snapshot:\n%s", n, text)
		}
	}
	res, err := b.Click(ctx, c, tab, Click{Ref: refs["Report"]})
	if err != nil || !slices.Equal(res.Downloads, []string{"report.txt"}) {
		t.Fatalf("download: %+v %v", res, err)
	}
	var dl Download
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		dls, err := b.Downloads(ctx, c)
		if err != nil || len(dls) != 1 {
			t.Fatalf("downloads %+v %v", dls, err)
		}
		if dl = dls[0]; dl.State != DownloadActive && dl.State != DownloadSaving {
			break
		}
	}
	if dl.State != DownloadSaved || dl.Path != "/workspace/downloads/report.txt" || ws.read(c.Owner.ID, "downloads/report.txt") != "hello report" {
		t.Fatalf("downloaded %+v: %q", dl, ws.read(c.Owner.ID, "downloads/report.txt"))
	}

	ws.write(t, c.Owner.ID, "cv.txt", "curriculum")
	ws.write(t, c.Owner.ID, "a.txt", "a")
	ws.write(t, c.Owner.ID, "b.txt", "b")
	if res, err := b.Upload(ctx, c, tab, Upload{Ref: refs["Photo"], Files: []string{"cv.txt"}}); err != nil || res.Title != "photo cv.txt 10" {
		t.Fatalf("upload to an input: %+v %v", res, err)
	}
	res, err = b.Click(ctx, c, tab, Click{Ref: refs["Attach"]})
	if err != nil || res.FileChooser != "open for files: answer it with browser_upload" {
		t.Fatalf("a click that opens a chooser: %+v %v", res, err)
	}
	if _, err := b.Upload(ctx, c, tab, Upload{Files: []string{"/workspace/a.txt", "b.txt"}}); err != nil {
		t.Fatalf("answer the chooser: %v", err)
	}
	var view *PageView
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if view, err = b.SnapshotImage(ctx, c, tab, true); err != nil || strings.Contains(view.Text, `"many a+b"`) {
			break
		}
	}
	if err != nil || !strings.Contains(view.Text, `"many a+b"`) || !strings.HasPrefix(string(view.Image), "\x89PNG") || view.NoImage != "" {
		t.Fatalf("the chooser's files, and an image: %v %d bytes\n%s", err, len(view.Image), view.Text)
	}
}

// TestSessionComputerPreviewDocker starts a coding session's computer for
// real, with the route to its own preview (ADR 0053, settled question 2).
// The session's profile has a desktop, which is its computer (settled
// question 3), and its agent checks the preview as an agent does, through
// the browser tools on its MCP server: browser_tabs gives the preview's
// address, which it opens by the URL people use and reads. The proxy
// refuses another preview, by its URL or its service's name, and the
// session's own service by its name. Removing the session removes the
// computer and its directory. It needs ICARO_TEST_COMPUTER_IMAGE.
func TestSessionComputerPreviewDocker(t *testing.T) {
	image := os.Getenv("ICARO_TEST_COMPUTER_IMAGE")
	if image == "" {
		t.Skip("set ICARO_TEST_COMPUTER_IMAGE (make image-computer)")
	}
	rt := os.Getenv("ICARO_TEST_RUNTIME")
	if rt == "" {
		rt = "runc"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	eng, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	proj, err := st.UpsertProject(ctx, &store.Project{Name: "app", RootPath: "/src/app"})
	if err != nil {
		t.Fatal(err)
	}
	ses := &store.SessionRow{Kind: "agent", ProjectID: proj.ID, Profile: "coder", Branch: "b", WorktreePath: t.TempDir(), Status: "running"}
	if err := st.CreateSession(ctx, ses); err != nil {
		t.Fatal(err)
	}
	owner := Session(ses.ID)

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	ns := hex.EncodeToString(suffix)
	// The previews' network, and two previews on it: the session's and
	// another session's.
	previews := "icaro-test-preview-" + ns
	dockerOut(t, "network", "create", previews)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", previews).Run() }) //nolint:gosec // the test's own network
	for alias, text := range map[string]string{"app-web": "own-preview", "other-web": "other-preview"} {
		name := "icaro-test-" + ns + "-" + alias
		dockerOut(t, "run", "-d", "--name", name, "--network", previews, "--network-alias", alias, "mirror.gcr.io/library/busybox:1.36",
			"sh", "-c", "mkdir /w && echo "+text+" > /w/index.html && exec httpd -f -p 8000 -h /w")
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() }) //nolint:gosec // the test's own container
	}

	dc := &container.DockerComputers{Engine: eng, HelperBinary: staticIcaro(t), Namespace: ns, PreviewNetwork: previews, Log: slog.Default()}
	t.Cleanup(func() { _ = dc.Sweep(context.Background(), nil) })
	cfg := &config.Config{
		Limits: config.Limits{MemoryMB: 2048, CPUs: 1, Pids: 1024},
		Profiles: map[string]config.ProfileConfig{"coder": {Agent: "claude", Egress: []string{}, Runtime: rt,
			Desktop: &config.DesktopConfig{Enabled: true, Resolution: "1280x800", ShmMB: 1024}}},
		Computers: config.ComputersConfig{MaxActive: 1, IdleTimeout: time.Hour, Image: image},
	}
	m := New(Options{Store: st, Config: cfg, Layout: paths.Layout{Root: t.TempDir()}, Runtime: dc, Log: slog.Default(),
		PickRuntime: func(ctx context.Context, configured string) (string, error) {
			return container.ComputerRuntime(ctx, eng, configured, false)
		},
		PreviewRoute: func(context.Context, string) (string, error) { return "app.localhost:8780=app-web:8000", nil }})
	rctx, rcancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() { _ = m.Run(rctx); close(runDone) }()
	<-m.started
	defer func() { rcancel(); <-runDone }()

	c, err := m.Ensure(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != store.ComputerRunning || c.Preview != "app.localhost:8780" || c.Profile != "desktop:coder" {
		t.Fatalf("computer %+v", c)
	}
	browserVersion(t, ctx, m, owner)
	b := NewBrowsers(BrowserOptions{Computers: m, Store: st, Workspaces: &fakeWorkspaces{root: t.TempDir()}, Log: slog.Default()})
	bctx, bcancel := context.WithCancel(ctx)
	bDone := make(chan struct{})
	go func() { _ = b.Run(bctx); close(bDone) }()
	<-b.started
	defer func() { bcancel(); <-bDone }()

	// The agent's check of its preview, through its MCP server.
	srv := mcp.NewServer("icaro", "test", "")
	RegisterSessionBrowserTools(srv, b)
	cl := mcp.InProcess(srv, mcp.Caller{SessionID: ses.ID})
	r, text := call(t, cl, ToolBrowserTabs, nil)
	m1 := regexp.MustCompile(`"preview": "([^"]+)"`).FindStringSubmatch(text)
	if r.IsError || m1 == nil || m1[1] != "http://app.localhost:8780/" {
		t.Fatalf("browser_tabs: %s", text)
	}
	r, text = call(t, cl, ToolBrowserOpen, map[string]any{"url": m1[1]})
	tab := regexp.MustCompile(`"tab": "([^"]+)"`).FindStringSubmatch(text)
	if r.IsError || tab == nil {
		t.Fatalf("browser_open: %s", text)
	}
	if r, text = call(t, cl, ToolBrowserSnapshot, map[string]any{"tab": tab[1]}); r.IsError || !strings.Contains(text, "own-preview") {
		t.Fatalf("the session's preview: %s", text)
	}
	caller := SessionCaller(ses.ID)
	for _, u := range []string{"http://other.localhost:8780/", "http://other-web:8000/", "http://app-web:8000/", "http://app.localhost:8000/"} {
		if _, err := b.Navigate(ctx, caller, tab[1], Navigation{URL: u}); err != nil {
			t.Fatalf("navigate %s: %v", u, err)
		}
		text, _, err := b.Snapshot(ctx, caller, tab[1])
		if err != nil || strings.Contains(text, "-preview") || !strings.Contains(text, "is not in this profile's egress allowlist") {
			t.Fatalf("%s was not refused: %v\n%s", u, err, text)
		}
	}

	// Removing the session removes its computer and its directory.
	browser, _, _ := m.Dirs(owner)
	if err := m.SessionRemoved(ctx, ses.ID); err != nil {
		t.Fatal(err)
	}
	if out := dockerOut(t, "ps", "-aq", "--filter", "label="+container.LabelComputer+"="+ns+"/"+c.ID); strings.TrimSpace(out) != "" {
		t.Fatalf("containers left: %s", out)
	}
	if _, err := os.Stat(filepath.Dir(browser)); !os.IsNotExist(err) {
		t.Fatalf("the session's computer directory was kept: %v", err)
	}
	if _, err := st.GetComputerByOwner(ctx, owner.Kind, owner.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the computer was kept: %v", err)
	}
}
