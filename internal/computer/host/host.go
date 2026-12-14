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
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"icaro/internal/computer/cdp"
)

var resolutionRe = regexp.MustCompile(`^[0-9]{3,5}x[0-9]{3,5}$`)

// Host is a running supervisor.
type Host struct {
	cfg Config
	log io.Writer
	// displayReady waits for the X display to accept clients.
	displayReady func(context.Context) error
	// restartDelay spaces the restarts of a program that exited.
	restartDelay time.Duration

	conns     chan net.Conn
	gone      chan net.Conn
	toClient  chan []byte
	browsers  chan io.WriteCloser
	toBrowser chan []byte
}

// New returns a supervisor for c, logging to log.
func New(c Config, log io.Writer) *Host {
	return &Host{
		cfg:          c.Defaults(),
		log:          log,
		displayReady: waitForDisplay,
		restartDelay: 2 * time.Second,
		conns:        make(chan net.Conn),
		gone:         make(chan net.Conn),
		toClient:     make(chan []byte),
		browsers:     make(chan io.WriteCloser),
		toBrowser:    make(chan []byte),
	}
}

func (h *Host) say(format string, args ...any) {
	_, _ = fmt.Fprintf(h.log, "%s icaro computer-host: %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// Run starts the desktop and the browser and serves the socket until ctx
// ends, then stops them.
func (h *Host) Run(ctx context.Context) error {
	c := h.cfg
	if c.Proxy == "" {
		return errors.New("computer-host: a proxy is required; the browser reaches nothing without one")
	}
	if !resolutionRe.MatchString(c.Resolution) {
		return fmt.Errorf("computer-host: resolution %q must be WIDTHxHEIGHT", c.Resolution)
	}
	ln, err := listen(c.Socket)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-ctx.Done(); _ = ln.Close() }()
	go h.clientOut(ctx)
	go h.browserIn(ctx)
	go h.accept(ctx, ln)

	if !c.MicroVM {
		h.say("warning: Chrome runs without its own sandbox and this computer has no microVM, so the container is the browser's only boundary (ADR 0048)")
	}
	done := make(chan struct{})
	go func() { h.keep(ctx, "display", c.Xvfb, XvfbArgs(c)); close(done) }()
	if err := h.displayReady(ctx); err != nil {
		cancel()
		<-done
		return fmt.Errorf("computer-host: the display did not start: %w", err)
	}
	waits := []chan struct{}{done}
	for _, p := range []struct {
		name, prog string
		args       []string
	}{{"window manager", c.WindowManager, nil}, {"VNC server", c.VNC, VNCArgs()}} {
		d := make(chan struct{})
		go func() { h.keep(ctx, p.name, p.prog, p.args); close(d) }()
		waits = append(waits, d)
	}
	h.keepBrowser(ctx)
	for _, d := range waits {
		<-d
	}
	return nil
}

// keep runs a program until ctx ends, restarting it when it exits.
func (h *Host) keep(ctx context.Context, name, prog string, args []string) {
	for ctx.Err() == nil {
		cmd := h.command(ctx, prog, args)
		err := cmd.Run()
		if ctx.Err() != nil {
			return
		}
		h.say("the %s exited (%v); restarting", name, err)
		h.pause(ctx)
	}
}

// keepBrowser runs Chrome until ctx ends, restarting it when it exits,
// with its DevTools pipe on descriptors 3 (commands) and 4 (replies).
func (h *Host) keepBrowser(ctx context.Context) {
	for ctx.Err() == nil {
		err := h.runBrowser(ctx)
		code := -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err == nil {
			code = 0
		}
		h.send(ctx, event(cdp.EventBrowserExited, map[string]int{"code": code}))
		if ctx.Err() != nil {
			return
		}
		h.say("the browser exited (%v); restarting", err)
		h.pause(ctx)
	}
}

func (h *Host) runBrowser(ctx context.Context) error {
	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = cmdR.Close()
		_ = cmdW.Close()
		return err
	}
	cmd := h.command(ctx, h.cfg.Browser, ChromeArgs(h.cfg))
	cmd.ExtraFiles = []*os.File{cmdR, outW}
	err = cmd.Start()
	// The child holds its own copies of its ends.
	_ = cmdR.Close()
	_ = outW.Close()
	if err != nil {
		_ = cmdW.Close()
		_ = outR.Close()
		return err
	}
	h.setBrowser(ctx, cmdW)
	h.send(ctx, event(cdp.EventBrowserStarted, nil))
	waitc := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		// What the browser wrote before it exited is still read, but a
		// process it left behind may hold the pipe open: the reading
		// stops when it finds nothing more for drainPipe.
		_ = outR.SetReadDeadline(time.Now().Add(drainPipe))
		waitc <- err
	}()
	// The reading ends when the browser exits, or when it closes its pipe
	// or writes past the frame limit; then it is done either way.
	if err := h.readBrowser(ctx, outR); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		h.say("reading the browser: %v", err)
	}
	_ = outR.Close()
	_ = cmd.Process.Kill()
	err = <-waitc
	h.setBrowser(ctx, nil)
	_ = cmdW.Close()
	return err
}

// drainPipe is how long the browser's pipe is read for after it exits.
const drainPipe = time.Second

// readBrowser relays the browser's NUL-terminated messages to the client
// as frames.
func (h *Host) readBrowser(ctx context.Context, r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), cdp.MaxFrame)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return 0, nil, errors.New("the browser's pipe ended inside a message")
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		h.send(ctx, bytes.Clone(sc.Bytes()))
	}
	return sc.Err()
}

func (h *Host) command(ctx context.Context, prog string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, prog, args...) //nolint:gosec // the image's own programs, with flags built here
	cmd.Env = append(os.Environ(), "DISPLAY="+Display)
	cmd.Stdout, cmd.Stderr = h.log, h.log
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func (h *Host) pause(ctx context.Context) {
	t := time.NewTimer(h.restartDelay)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func (h *Host) send(ctx context.Context, frame []byte) {
	select {
	case h.toClient <- frame:
	case <-ctx.Done():
	}
}

func (h *Host) setBrowser(ctx context.Context, w io.WriteCloser) {
	select {
	case h.browsers <- w:
	case <-ctx.Done():
	}
}

// accept hands each new connection to clientOut, which drops the one
// before: the newest bridge wins, as after a daemon restart.
func (h *Host) accept(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case h.conns <- conn:
		case <-ctx.Done():
			_ = conn.Close()
			return
		}
		go h.readClient(ctx, conn)
	}
}

// readClient relays a client's frames to the browser until it ends.
func (h *Host) readClient(ctx context.Context, conn net.Conn) {
	for {
		frame, err := cdp.ReadFrame(conn)
		if err != nil {
			select {
			case h.gone <- conn:
			case <-ctx.Done():
			}
			return
		}
		select {
		case h.toBrowser <- frame:
		case <-ctx.Done():
			return
		}
	}
}

// clientOut owns the current client connection and writes to it.
func (h *Host) clientOut(ctx context.Context) {
	var cur net.Conn
	drop := func() {
		if cur != nil {
			_ = cur.Close()
			cur = nil
		}
	}
	defer drop()
	for {
		select {
		case conn := <-h.conns:
			drop()
			cur = conn
		case conn := <-h.gone:
			if conn == cur {
				drop()
			} else {
				_ = conn.Close()
			}
		case frame := <-h.toClient:
			if cur != nil && cdp.WriteFrame(cur, frame) != nil {
				drop()
			}
		case <-ctx.Done():
			return
		}
	}
}

// browserIn owns the browser's command pipe and writes to it. A command
// sent while the browser is down is answered with an error at once.
func (h *Host) browserIn(ctx context.Context) {
	var cur io.WriteCloser
	for {
		select {
		case w := <-h.browsers:
			cur = w
		case frame := <-h.toBrowser:
			if bytes.IndexByte(frame, 0) >= 0 {
				// It would split into two messages on the pipe.
				h.say("dropped a command holding a NUL byte")
				continue
			}
			if cur != nil {
				if _, err := cur.Write(append(frame, 0)); err == nil {
					continue
				}
				cur = nil
			}
			if reply := notRunning(frame); reply != nil {
				h.send(ctx, reply)
			}
		case <-ctx.Done():
			return
		}
	}
}

// notRunning answers a command the browser cannot take.
func notRunning(frame []byte) []byte {
	var m struct {
		ID        int64  `json:"id"`
		SessionID string `json:"sessionId,omitempty"`
	}
	if json.Unmarshal(frame, &m) != nil || m.ID <= 0 {
		return nil
	}
	b, _ := json.Marshal(cdp.Message{ID: m.ID, SessionID: m.SessionID, Error: &cdp.Error{Code: cdp.CodeBrowserDown, Message: "the browser is not running"}})
	return b
}

func event(method string, params any) []byte {
	raw := json.RawMessage(`{}`)
	if params != nil {
		raw, _ = json.Marshal(params)
	}
	b, _ := json.Marshal(cdp.Message{Method: method, Params: raw})
	return b
}

// listen serves path with mode 0600 in a 0700 directory.
func listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory: 0700 is owner-only
		return nil, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// waitForDisplay waits for the display's abstract socket.
func waitForDisplay(ctx context.Context) error {
	return waitForSocket(ctx, "@/tmp/.X11-unix/X"+strings.TrimPrefix(Display, ":"))
}

// waitForSocket polls a Unix socket until it accepts, for up to 10 s.
func waitForSocket(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var d net.Dialer
	for {
		conn, err := d.DialContext(ctx, "unix", addr)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Bridge joins in and out to the supervisor's socket at path until either
// side ends: the daemon runs it with `docker exec -i`.
func Bridge(ctx context.Context, path string, in io.Reader, out io.Writer) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	go func() {
		_, _ = io.Copy(conn, in)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	_, err = io.Copy(out, conn)
	return err
}
