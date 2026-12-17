package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/computer/cdp"
)

// The test binary stands in for the programs the supervisor runs: with
// --remote-debugging-pipe it is a browser speaking CDP on descriptors 3
// and 4; with no arguments (the window manager) it exits at once; with
// any other arguments it records them and waits to be stopped.
func TestMain(m *testing.M) {
	if os.Getenv("ICARO_HOST_STANDIN") == "1" {
		os.Exit(standIn(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func standIn(args []string) int {
	if len(args) == 0 {
		return 1
	}
	if f := os.Getenv("ICARO_HOST_ARGS"); f != "" {
		if out, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintln(out, strings.Join(args, " "))
			_ = out.Close()
		}
	}
	if !slices.Contains(args, "--remote-debugging-pipe") {
		select {}
	}
	in, out := os.NewFile(3, "cdp-in"), os.NewFile(4, "cdp-out")
	_, _ = out.Write([]byte(`{"method":"Target.targetCreated","params":{}}` + "\x00"))
	r := bufio.NewReader(in)
	for {
		msg, err := r.ReadBytes(0)
		if err != nil {
			return 0
		}
		var m cdp.Message
		_ = json.Unmarshal(msg[:len(msg)-1], &m)
		switch m.Method {
		case "Test.exit":
			return 7
		case "Test.garbage":
			_, _ = out.Write([]byte(`{"id":1`))
			return 0
		}
		reply, _ := json.Marshal(cdp.Message{ID: m.ID, SessionID: m.SessionID, Result: json.RawMessage(`{"method":"` + m.Method + `"}`)})
		_, _ = out.Write(append(reply, 0))
	}
}

func testHost(t *testing.T) (*Host, string) {
	t.Helper()
	t.Setenv("ICARO_HOST_STANDIN", "1")
	dir := t.TempDir()
	t.Setenv("ICARO_HOST_ARGS", filepath.Join(dir, "args"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logf, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logf.Close() })
	h := New(Config{Proxy: "proxy:3128", Resolution: "1280x800", Socket: filepath.Join(dir, "run", "s.sock"),
		Xvfb: self, WindowManager: self, VNC: self, Browser: self}, logf)
	h.displayReady = func(context.Context) error { return nil }
	h.restartDelay = 10 * time.Millisecond
	return h, dir
}

// bridged connects a client through Bridge and returns its frames.
type bridged struct {
	in     *io.PipeWriter
	out    *io.PipeReader
	frames chan cdp.Message
	done   chan error
}

func bridge(t *testing.T, ctx context.Context, socket string) *bridged {
	t.Helper()
	var err error
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err = os.Stat(socket)
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	b := &bridged{in: inW, out: outR, frames: make(chan cdp.Message, 64), done: make(chan error, 1)}
	go func() { b.done <- Bridge(ctx, socket, inR, outW); _ = outW.Close() }()
	go func() {
		defer close(b.frames)
		for {
			p, err := cdp.ReadFrame(outR)
			if err != nil {
				return
			}
			m, err := cdp.Decode(p)
			if err != nil {
				t.Errorf("the supervisor sent %s: %v", p, err)
				return
			}
			b.frames <- m
		}
	}()
	return b
}

func (b *bridged) send(t *testing.T, msg string) {
	t.Helper()
	if err := cdp.WriteFrame(b.in, []byte(msg)); err != nil {
		t.Fatal(err)
	}
}

// next returns the next message satisfying want, skipping others.
func (b *bridged) next(t *testing.T, want func(cdp.Message) bool) cdp.Message {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-b.frames:
			if !ok {
				t.Fatal("the bridge closed")
			}
			if want(m) {
				return m
			}
		case <-timeout:
			t.Fatal("timed out")
		}
	}
}

func reply(id int64) func(cdp.Message) bool { return func(m cdp.Message) bool { return m.ID == id } }
func named(method string) func(cdp.Message) bool {
	return func(m cdp.Message) bool { return m.Method == method }
}

func TestHostRelaysTheBrowser(t *testing.T) {
	h, dir := testHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- h.Run(ctx) }()

	c := bridge(t, ctx, h.cfg.Socket)
	// A command reaches the browser with its session and comes back. The
	// socket is up before the browser: until it runs, commands are
	// refused at once.
	for id := int64(100); ; id++ {
		c.send(t, fmt.Sprintf(`{"id":%d,"method":"Page.enable","sessionId":"S1"}`, id))
		m := c.next(t, reply(id))
		if m.Error != nil && m.Error.Code == cdp.CodeBrowserDown {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if m.SessionID != "S1" || string(m.Result) != `{"method":"Page.enable"}` {
			t.Fatalf("%+v", m)
		}
		break
	}
	for _, p := range []string{h.cfg.Socket, filepath.Dir(h.cfg.Socket)} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s: %v %v", p, fi.Mode(), err)
		}
	}

	// The browser crashes: the client hears it, and a new one starts.
	c.send(t, `{"id":2,"method":"Test.exit"}`)
	if m := c.next(t, named(cdp.EventBrowserExited)); string(m.Params) != `{"code":7}` {
		t.Fatalf("exit %s", m.Params)
	}
	c.next(t, named(cdp.EventBrowserStarted))
	c.next(t, named("Target.targetCreated"))
	c.send(t, `{"id":3,"method":"Page.reload"}`)
	c.next(t, reply(3))

	// A message the pipe cuts short ends that browser too.
	c.send(t, `{"id":4,"method":"Test.garbage"}`)
	c.next(t, named(cdp.EventBrowserExited))
	c.next(t, named(cdp.EventBrowserStarted))

	// A second bridge replaces the first.
	c2 := bridge(t, ctx, h.cfg.Socket)
	select {
	case <-c.done: //nolint:errcheck // the bridge ending is what is checked
	case <-time.After(10 * time.Second):
		t.Fatal("the first bridge stayed connected")
	}
	c2.send(t, `{"id":5,"method":"DOM.enable"}`)
	c2.next(t, reply(5))
	// A bridge that ends its input is let go.
	_ = c2.in.Close()
	select {
	case <-c2.done: //nolint:errcheck // the bridge ending is what is checked
	case <-time.After(10 * time.Second):
		t.Fatal("the bridge stayed after its input ended")
	}

	cancel()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, want := range []string{":99 -screen 0 1280x800x24 -nolisten tcp -nolisten unix", "-localhost -rfbport 5900", "-nosel",
		"--remote-debugging-pipe", "--proxy-server=http://proxy:3128", "--proxy-bypass-list=<-loopback>", "--window-size=1280,800"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("no %q in the programs' arguments:\n%s", want, args)
		}
	}
	logs, _ := os.ReadFile(filepath.Join(dir, "log"))
	for _, want := range []string{"the window manager exited", "the browser exited", "no microVM", "pipe ended inside a message"} {
		if !strings.Contains(string(logs), want) {
			t.Errorf("no %q in the log:\n%s", want, logs)
		}
	}
}

func TestHostBrowserDown(t *testing.T) {
	h, _ := testHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.browserIn(ctx)
	// No browser yet: a command is answered at once; an event is dropped.
	h.toBrowser <- []byte(`{"id":9,"method":"Page.enable","sessionId":"S2"}`)
	m, err := cdp.Decode(<-h.toClient)
	if err != nil || m.ID != 9 || m.SessionID != "S2" || m.Error == nil || m.Error.Code != cdp.CodeBrowserDown {
		t.Fatalf("%+v %v", m, err)
	}
	h.toBrowser <- []byte(`{"method":"Page.x"}`)
	h.toBrowser <- []byte("{\"id\":10,\"method\":\"Page.\x00x\"}")
	// A browser whose pipe broke is down too.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	h.browsers <- w
	h.toBrowser <- []byte(`{"id":11,"method":"Page.enable"}`)
	if m, _ := cdp.Decode(<-h.toClient); m.ID != 11 || m.Error == nil {
		t.Fatalf("%+v", m)
	}
	_ = w.Close()
	if notRunning([]byte(`not json`)) != nil || notRunning([]byte(`{"method":"Page.x"}`)) != nil {
		t.Fatal("only commands get an answer")
	}
}

func TestHostRefuses(t *testing.T) {
	h, dir := testHost(t)
	h.cfg.Proxy = ""
	if err := h.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "proxy") {
		t.Fatal(err)
	}
	h.cfg.Proxy, h.cfg.Resolution = "p:1", "big"
	if err := h.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "resolution") {
		t.Fatal(err)
	}
	h.cfg.Resolution = "1280x800"
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.Socket = filepath.Join(blocker, "s.sock")
	if err := h.Run(context.Background()); err == nil {
		t.Fatal("a socket under a file")
	}
	h.cfg.Socket = filepath.Join(dir, "ok", "s.sock")
	h.displayReady = func(context.Context) error { return errors.New("no X") }
	if err := h.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "display did not start") {
		t.Fatal(err)
	}
}

func TestHostBrowserMissing(t *testing.T) {
	h, dir := testHost(t)
	h.cfg.Browser = filepath.Join(dir, "no-such-browser")
	h.cfg.MicroVM = true
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- h.Run(ctx) }()
	c := bridge(t, ctx, h.cfg.Socket)
	if m := c.next(t, named(cdp.EventBrowserExited)); string(m.Params) != `{"code":-1}` {
		t.Fatalf("%s", m.Params)
	}
	cancel()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if logs, _ := os.ReadFile(filepath.Join(dir, "log")); bytes.Contains(logs, []byte("no microVM")) {
		t.Fatal("a microVM computer is not warned about")
	}
}

func TestWaitForSocket(t *testing.T) {
	name := fmt.Sprintf("@icaro-test-%d", time.Now().UnixNano())
	ln, err := net.Listen("unix", name)
	if err != nil {
		t.Skip("no abstract sockets:", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if err := waitForSocket(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := waitForSocket(ctx, name+"-missing"); err == nil {
		t.Fatal("a socket nobody serves")
	}
	done, stop := context.WithCancel(context.Background())
	stop()
	if err := waitForDisplay(done); err == nil {
		t.Fatal("a cancelled wait")
	}
}

func TestBridgeNoSupervisor(t *testing.T) {
	if err := Bridge(context.Background(), filepath.Join(t.TempDir(), "none.sock"), strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("no supervisor")
	}
}

func TestDefaultsAndArgs(t *testing.T) {
	c := Config{Proxy: "p:3128"}.Defaults()
	if c.Resolution != "1920x1080" || c.Profile != ProfileDir || c.Downloads != DownloadsDir || c.Socket != Socket || c.Browser != "icaro-browser" ||
		c.Xvfb != "Xvfb" || c.VNC != "x11vnc" || c.WindowManager != "openbox" {
		t.Fatalf("%+v", c)
	}
	args := ChromeArgs(c)
	for _, forbidden := range []string{"--remote-debugging-port", "--remote-debugging-address"} {
		for _, a := range args {
			if strings.HasPrefix(a, forbidden) {
				t.Fatalf("Chrome must not listen: %s", a)
			}
		}
	}
	for _, want := range []string{"--disable-quic", "--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-background-networking",
		"--user-data-dir=" + ProfileDir} {
		if !slices.Contains(args, want) {
			t.Fatalf("no %s in %v", want, args)
		}
	}
}

func TestListenRefuses(t *testing.T) {
	dir := t.TempDir()
	// A directory where the socket goes cannot be removed.
	taken := filepath.Join(dir, "taken")
	if err := os.MkdirAll(filepath.Join(taken, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := listen(taken); err == nil {
		t.Fatal("a directory in the socket's place")
	}
	if _, err := listen(filepath.Join(dir, strings.Repeat("s", 120))); err == nil {
		t.Fatal("a path too long for a socket")
	}
}

// TestHostEdges: the goroutines let go when the supervisor stops, and a
// client that cannot be written to is dropped.
func TestHostEdges(t *testing.T) {
	h, dir := testHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ln, err := net.Listen("unix", filepath.Join(dir, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan struct{})
	go func() { h.accept(ctx, ln); close(accepted) }()
	conn, err := net.Dial("unix", filepath.Join(dir, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	<-accepted
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("a connection after the stop is closed")
	}

	a, b := net.Pipe()
	read := make(chan struct{})
	go func() { h.readClient(ctx, a); close(read) }()
	if err := cdp.WriteFrame(b, []byte(`{"id":1,"method":"Page.enable"}`)); err != nil {
		t.Fatal(err)
	}
	<-read
	_ = b.Close()
	a2, b2 := net.Pipe()
	go func() { h.readClient(ctx, a2) }()
	_ = b2.Close()

	live, stop := context.WithCancel(context.Background())
	defer stop()
	go h.clientOut(live)
	broken, peer := net.Pipe()
	_ = peer.Close()
	h.conns <- broken
	h.toClient <- []byte(`{"method":"Page.x"}`)
	// Nothing is connected now: a frame is dropped.
	h.toClient <- []byte(`{"method":"Page.y"}`)
	other, otherPeer := net.Pipe()
	h.gone <- other
	if _, err := otherPeer.Read(make([]byte, 1)); err == nil {
		t.Fatal("a stale connection that ended is closed")
	}
}
