//go:build integration

package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"icaro/internal/computer/cdp"
	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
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
	b := NewBrowsers(BrowserOptions{Computers: m, Store: st, Log: slog.Default()})
	bctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = b.Run(bctx); close(done) }()
	<-b.started
	defer func() { cancel(); <-done }()
	c := Caller{Bot: owner.ID, Thread: "th_1", Delivery: "d_1"}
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
	if err := b.Close(ctx, c, tab); err != nil {
		t.Fatal(err)
	}
	if tabs, err := b.Tabs(ctx, c); err != nil || len(tabs) != 0 {
		t.Fatalf("tabs after close: %+v %v", tabs, err)
	}
}
