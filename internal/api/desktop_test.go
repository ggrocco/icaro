package api

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/bots"
	"icaro/internal/computer"
	"icaro/internal/crypto"
	"icaro/internal/service"
	"icaro/internal/service/desktopsvc"
	"icaro/internal/session"
	"icaro/internal/store"
	"icaro/internal/vault"
)

type fakeDesktops struct {
	stream func(ctx context.Context, in io.Reader, out io.Writer) error
}

func (f *fakeDesktops) Desktop(_ context.Context, id string) (*session.DesktopTarget, error) {
	if id != "s1" {
		return nil, session.ErrNotFound
	}
	return &session.DesktopTarget{SessionID: "s1", Profile: "browser"}, nil
}

func (f *fakeDesktops) Get(_ context.Context, id string) (*session.Session, error) {
	if id != "s1" {
		return nil, session.ErrNotFound
	}
	return &session.Session{ID: "s1", Profile: "browser"}, nil
}

func (f *fakeDesktops) DesktopStream(ctx context.Context, _ string, in io.Reader, out io.Writer) error {
	return f.stream(ctx, in, out)
}

// deskBots finds the fixture's one bot.
type deskBots map[string]*bots.Bot

func (b deskBots) Get(_ context.Context, ref string) (*bots.Bot, error) {
	if x, ok := b[ref]; ok {
		return x, nil
	}
	return nil, bots.ErrNotFound
}

// deskComputers keeps computer rows in the store and streams like the
// session desktops.
type deskComputers struct {
	st   *store.Store
	desk *fakeDesktops
}

// HasComputer: the sessions here keep their own desktops.
func (c *deskComputers) HasComputer(context.Context, computer.Owner) bool { return false }

func (c *deskComputers) Get(ctx context.Context, o computer.Owner) (*computer.Computer, error) {
	row, err := c.st.GetComputerByOwner(ctx, o.Kind, o.ID)
	if err != nil {
		return &computer.Computer{OwnerKind: o.Kind, OwnerID: o.ID}, nil
	}
	return &computer.Computer{ID: row.ID, OwnerKind: o.Kind, OwnerID: o.ID}, nil
}

func (c *deskComputers) Ensure(ctx context.Context, o computer.Owner) (*computer.Computer, error) {
	if _, err := c.st.EnsureComputer(ctx, o.Kind, o.ID, "web"); err != nil {
		return nil, err
	}
	return c.Get(ctx, o)
}

func (c *deskComputers) Desktop(ctx context.Context, _ computer.Owner, in io.Reader, out io.Writer) error {
	return c.desk.stream(ctx, in, out)
}

type failingAudit struct{}

func (failingAudit) Record(context.Context, vault.Actor, string, string, string) error {
	return errors.New("audit down")
}

type desktopFixture struct {
	srv         *httptest.Server
	v           *vault.Service
	write, read string
	desk        *fakeDesktops
}

func newDesktopFixture(t *testing.T, audit desktopsvc.Audit) *desktopFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(service.New(service.Options{Store: st, Key: key, LogsDir: t.TempDir(), Log: quiet}), quiet)
	f := &desktopFixture{v: vault.New(st, key), desk: &fakeDesktops{}}
	if audit == nil {
		audit = f.v
	}
	d := desktopsvc.New(f.desk, audit)
	// The viewers' hub and one bot with a computer (ADR 0056).
	row := &store.BotRow{Name: "scout", Profile: "claude", Computer: "web"}
	if err := st.CreateBot(ctx, row); err != nil {
		t.Fatal(err)
	}
	hub := computer.NewViewers(computer.ViewerOptions{Store: st, Audit: d.AuditLease, Tick: time.Hour, Log: quiet})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = hub.Run(runCtx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for {
		if _, err := hub.Holder(ctx, computer.SessionScreen("x")); err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	d.SetLeases(hub)
	d.SetComputers(deskBots{"scout": {ID: row.ID, Name: "scout", Profile: "claude", Computer: "web", Status: bots.StatusActive}},
		&deskComputers{st: st, desk: f.desk})
	RegisterDesktop(s, d)
	f.srv = httptest.NewServer(s.Handler())
	t.Cleanup(f.srv.Close)
	for _, tok := range []struct {
		name, scope string
		dst         *string
	}{{"writer", store.ScopeWrite, &f.write}, {"reader", store.ScopeRead, &f.read}} {
		plain, hash, _ := crypto.NewToken()
		if _, err := st.CreateToken(ctx, tok.name, hash, tok.scope); err != nil {
			t.Fatal(err)
		}
		*tok.dst = plain
	}
	return f
}

type wsClient struct {
	c net.Conn
	r *bufio.Reader
}

// open sends a session desktop handshake and returns the response.
func (f *desktopFixture) open(t *testing.T, id, tok string, headers ...string) (*wsClient, *http.Response) {
	t.Helper()
	return f.openPath(t, "/api/v1/sessions/"+id+"/desktop", tok, headers...)
}

// openPath sends a desktop handshake to path and returns the response.
func (f *desktopFixture) openPath(t *testing.T, path, tok string, headers ...string) (*wsClient, *http.Response) {
	t.Helper()
	u := strings.TrimPrefix(f.srv.URL, "http://")
	c, err := net.Dial("tcp", u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	req := "GET " + path + " HTTP/1.1\r\nHost: " + u + "\r\nAuthorization: Bearer " + tok + "\r\n" +
		strings.Join(headers, "") + "\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &wsClient{c: c, r: r}, resp
}

const upgrade = "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: binary\r\n"

func (c *wsClient) send(op byte, p []byte) {
	h := []byte{0x80 | op, 0x80 | byte(len(p)&0x7f), 0, 0, 0, 0} // short payloads, a zero mask
	_, _ = c.c.Write(append(h, p...))
}

func (c *wsClient) recv(t *testing.T) (byte, []byte) {
	t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var h [2]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		t.Fatal(err)
	}
	n := int(h[1] & 0x7f)
	if n == 126 {
		var b [2]byte
		_, _ = io.ReadFull(c.r, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	}
	p := make([]byte, n)
	_, _ = io.ReadFull(c.r, p)
	return h[0] & 0x0f, p
}

// audit waits for the desktop rows to be written.
func (f *desktopFixture) audit(t *testing.T, want int) []vault.AuditRecord {
	t.Helper()
	for range 200 {
		rows, err := f.v.Audit(context.Background(), vault.AuditFilter{SessionID: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) >= want {
			return rows
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d audit rows", want)
	return nil
}

func TestDesktopViewer(t *testing.T) {
	f := newDesktopFixture(t, nil)
	got := make(chan string, 1)
	f.desk.stream = func(_ context.Context, in io.Reader, out io.Writer) error {
		_, _ = out.Write([]byte("RFB 003.008\n"))
		b, _ := io.ReadAll(in) // until the viewer closes
		got <- string(b)
		return nil
	}
	c, resp := f.open(t, "s1", f.write, upgrade)
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Protocol") != "binary" {
		t.Fatal(resp.Status)
	}
	if op, p := c.recv(t); op != 2 || string(p) != "RFB 003.008\n" {
		t.Fatalf("%x %q", op, p)
	}
	// The viewer's input passes the RFB filter: a view-only connection's
	// keys are dropped.
	c.send(2, []byte(rfbHello+rfbKey+rfbRefresh))
	c.send(8, []byte{0x03, 0xe8})
	if op, _ := c.recv(t); op != 8 {
		t.Fatalf("close: %x", op)
	}
	if s := <-got; s != "RFB 003.008\n\x01\x01"+rfbRefresh {
		t.Fatalf("%q", s)
	}
	rows := f.audit(t, 2)
	if rows[0].Action != vault.ActionDesktopClose || rows[0].Outcome != vault.OutcomeOK || rows[1].Action != vault.ActionDesktop ||
		rows[1].Principal != "token:writer" || rows[1].Profile != "browser" {
		t.Fatalf("%+v", rows)
	}
}

func TestDesktopRelayError(t *testing.T) {
	f := newDesktopFixture(t, nil)
	f.desk.stream = func(context.Context, io.Reader, io.Writer) error { return errors.New("relay exited 1") }
	c, resp := f.open(t, "s1", f.write, upgrade)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatal(resp.Status)
	}
	_ = c
	rows := f.audit(t, 2)
	if rows[0].Action != vault.ActionDesktopClose || rows[0].Outcome != vault.OutcomeError || !strings.Contains(rows[0].Reason, "relay exited 1") {
		t.Fatalf("%+v", rows[0])
	}
}

func TestDesktopRelayIgnoresTheEnd(t *testing.T) {
	old := desktopRelayWait
	desktopRelayWait = 50 * time.Millisecond
	t.Cleanup(func() { desktopRelayWait = old })
	f := newDesktopFixture(t, nil)
	f.desk.stream = func(ctx context.Context, _ io.Reader, _ io.Writer) error {
		<-ctx.Done() // a relay that only stops when cancelled
		return ctx.Err()
	}
	c, _ := f.open(t, "s1", f.write, upgrade)
	c.send(8, nil)
	rows := f.audit(t, 2)
	if rows[0].Action != vault.ActionDesktopClose || rows[0].Outcome != vault.OutcomeOK {
		t.Fatalf("%+v", rows[0])
	}
}

func TestDesktopRefusals(t *testing.T) {
	f := newDesktopFixture(t, nil)
	f.desk.stream = func(context.Context, io.Reader, io.Writer) error { return nil }
	for name, tc := range map[string]struct {
		id, tok string
		headers []string
		want    int
	}{
		"read scope":   {"s1", f.read, []string{upgrade}, http.StatusForbidden},
		"cross origin": {"s1", f.write, []string{upgrade, "Origin: https://evil.example\r\n"}, http.StatusForbidden},
		"bad origin":   {"s1", f.write, []string{upgrade, "Origin: ::\r\n"}, http.StatusForbidden},
		"not upgrade":  {"s1", f.write, nil, http.StatusBadRequest},
		"no session":   {"nope", f.write, []string{upgrade}, http.StatusNotFound},
		"bad version":  {"s1", f.write, []string{"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 8\r\n"}, http.StatusBadRequest},
	} {
		if _, resp := f.open(t, tc.id, tc.tok, tc.headers...); resp.StatusCode != tc.want {
			t.Errorf("%s: %s", name, resp.Status)
		}
	}
	// The refused handshake still closes the open it recorded.
	rows := f.audit(t, 2)
	if rows[0].Action != vault.ActionDesktopClose || rows[0].Outcome != vault.OutcomeError {
		t.Fatalf("%+v", rows)
	}
	// A same-origin page may open it.
	u := strings.TrimPrefix(f.srv.URL, "http://")
	if _, resp := f.open(t, "s1", f.write, upgrade, "Origin: http://"+u+"\r\n"); resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatal(resp.Status)
	}
}

func TestDesktopAuditFailsClosed(t *testing.T) {
	f := newDesktopFixture(t, failingAudit{})
	f.desk.stream = func(context.Context, io.Reader, io.Writer) error {
		t.Error("streamed without an audit row")
		return nil
	}
	if _, resp := f.open(t, "s1", f.write, upgrade); resp.StatusCode != http.StatusInternalServerError {
		t.Fatal(resp.Status)
	}
}

const (
	rfbHello   = "RFB 003.008\n\x01\x00"
	rfbKey     = "\x04\x01\x00\x00\x00\x00\x00\x41"
	rfbRefresh = "\x03\x00\x00\x00\x00\x00\x00\x0a\x00\x0a"
	viewerA    = "viewer-aaaaaaaaaaaa"
	viewerB    = "viewer-bbbbbbbbbbbb"
)

// relayedTo waits until the chunks on got add up to want.
func relayedTo(t *testing.T, got chan string, want string) {
	t.Helper()
	var b strings.Builder
	for b.Len() < len(want) {
		select {
		case s := <-got:
			b.WriteString(s)
		case <-time.After(5 * time.Second):
			t.Fatalf("relayed %q, want %q", b.String(), want)
		}
	}
	if b.String() != want {
		t.Fatalf("relayed %q, want %q", b.String(), want)
	}
}

func (f *desktopFixture) do(t *testing.T, method, path, tok, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, f.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestDesktopControl: a viewer connection types only while it holds the
// desktop's lease, taken and handed back over the API (ADR 0056).
func TestDesktopControl(t *testing.T) {
	f := newDesktopFixture(t, nil)
	got := make(chan string, 64)
	f.desk.stream = func(_ context.Context, in io.Reader, out io.Writer) error {
		_, _ = out.Write([]byte("RFB 003.008\n"))
		buf := make([]byte, 256)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				got <- string(buf[:n])
			}
			if err != nil {
				return nil
			}
		}
	}
	type step struct {
		method, path, tok, body string
		code                    int
		want                    string
	}
	run := func(steps []step) {
		t.Helper()
		for _, s := range steps {
			code, body := f.do(t, s.method, s.path, s.tok, s.body)
			if code != s.code || !strings.Contains(body, s.want) {
				t.Fatalf("%s %s: %d %s, want %d %q", s.method, s.path, code, body, s.code, s.want)
			}
		}
	}

	// A session desktop.
	c, resp := f.openPath(t, "/api/v1/sessions/s1/desktop?viewer="+viewerA, f.write, upgrade)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatal(resp.Status)
	}
	c.recv(t)
	c.send(2, []byte(rfbHello+rfbKey+rfbRefresh))
	relayedTo(t, got, "RFB 003.008\n\x01\x01"+rfbRefresh)
	const control = "/api/v1/sessions/s1/desktop/control"
	run([]step{
		{"POST", control, f.read, `{"viewer":"` + viewerA + `"}`, 403, ""},
		{"POST", control, f.write, `{"viewer":`, 400, "invalid JSON"},
		{"POST", control, f.write, `{}`, 400, "viewer is required"},
		{"POST", control, f.write, `{"viewer":"viewer-nope-0000000"}`, 409, "open the desktop first"},
		{"POST", "/api/v1/sessions/nope/desktop/control", f.write, `{"viewer":"` + viewerA + `"}`, 404, ""},
		{"POST", control, f.write, `{"viewer":"` + viewerA + `"}`, 200, `"status": "active"`},
	})
	c.send(2, []byte(rfbKey))
	relayedTo(t, got, rfbKey)
	run([]step{
		{"DELETE", control, f.read, "", 403, ""},
		{"DELETE", control, f.write, "", 200, `"outcome": "returned"`},
		{"DELETE", control, f.write, "", 409, "nobody has control"},
	})
	c.send(2, []byte(rfbKey+rfbRefresh))
	relayedTo(t, got, rfbRefresh)
	c.send(8, nil)
	if _, resp := f.openPath(t, "/api/v1/sessions/s1/desktop?viewer=short", f.write, upgrade); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a bad viewer id: %s", resp.Status)
	}

	// A bot's computer: opening its desktop starts it.
	const takeover = "/api/v1/bots/scout/computer/takeover"
	run([]step{
		{"GET", takeover, f.read, "", 200, `"takeover": null`},
		{"GET", "/api/v1/bots/nope/computer/takeover", f.read, "", 404, ""},
		{"POST", takeover, f.write, `{"viewer":"` + viewerB + `"}`, 409, "never run"},
	})
	b, resp := f.openPath(t, "/api/v1/bots/scout/computer/desktop?viewer="+viewerB, f.write, upgrade)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatal(resp.Status)
	}
	b.recv(t)
	b.send(2, []byte(rfbHello))
	relayedTo(t, got, "RFB 003.008\n\x01\x01")
	run([]step{
		{"POST", takeover, f.read, `{"viewer":"` + viewerB + `"}`, 403, ""},
		{"POST", takeover, f.write, `{"viewer":`, 400, ""},
		{"POST", takeover, f.write, `{"viewer":"` + viewerB + `"}`, 200, `"actor": "token:writer"`},
		{"GET", takeover, f.read, "", 200, `"status": "active"`},
		{"POST", takeover + "/return", f.read, "", 403, ""},
		{"POST", takeover + "/return", f.write, "", 200, `"outcome": "returned"`},
		{"POST", takeover + "/return", f.write, "", 409, ""},
		{"POST", takeover, f.write, `{"viewer":"` + viewerB + `"}`, 200, `"status": "active"`},
		{"POST", takeover + "/cancel", f.read, "", 403, ""},
		{"POST", takeover + "/cancel", f.write, "", 200, `"outcome": "cancelled"`},
		{"POST", takeover + "/cancel", f.write, "", 409, ""},
	})
	b.send(8, nil)

	// Each lease's start and end is in the vault's trail.
	for _, action := range []string{vault.ActionDesktopControl, vault.ActionDesktopControlEnd} {
		rows, err := f.v.Audit(context.Background(), vault.AuditFilter{Action: action})
		if err != nil || len(rows) != 3 || rows[0].Principal != "token:writer" {
			t.Fatalf("%s: %+v %v", action, rows, err)
		}
	}
}

// standIn plays x11vnc: it speaks the server's side of the RFB 3.8
// handshake and records each message the viewer's input carries after
// the daemon's filter.
type standIn struct {
	events chan string
}

func (s *standIn) serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	if _, err := out.Write([]byte("RFB 003.008\n")); err != nil {
		return err
	}
	ver := make([]byte, 12)
	if _, err := io.ReadFull(r, ver); err != nil {
		return err
	}
	if _, err := out.Write([]byte{1, 1}); err != nil { // one security type: None
		return err
	}
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return err
	}
	if _, err := out.Write([]byte{0, 0, 0, 0}); err != nil { // SecurityResult OK
		return err
	}
	if _, err := io.ReadFull(r, b[:]); err != nil { // ClientInit
		return err
	}
	s.events <- fmt.Sprintf("shared=%d", b[0])
	init := []byte{0, 64, 0, 48, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0, 0, 0, 0, 4}
	if _, err := out.Write(append(init, "test"...)); err != nil {
		return err
	}
	for {
		t, err := r.ReadByte()
		if err != nil {
			return nil
		}
		var n int
		var name string
		switch t {
		case 0:
			n, name = 19, "pixel-format"
		case 2:
			var h [3]byte
			if _, err := io.ReadFull(r, h[:]); err != nil {
				return err
			}
			n, name = 4*int(binary.BigEndian.Uint16(h[1:])), "encodings"
		case 3:
			n, name = 9, "update"
		case 4:
			n, name = 7, "key"
		case 5:
			n, name = 5, "pointer"
		default:
			s.events <- fmt.Sprintf("unknown %d", t)
			return nil
		}
		if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
			return err
		}
		s.events <- name
	}
}

// next waits for the stand-in's next recorded message.
func (s *standIn) next(t *testing.T) string {
	t.Helper()
	select {
	case e := <-s.events:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("the stand-in recorded nothing")
		return ""
	}
}

// TestDesktopStandIn: a viewer without the lease sends key and pointer
// events that never reach x11vnc, on a session desktop and on a bot's
// computer; only the connection holding the lease types (ADR 0056).
func TestDesktopStandIn(t *testing.T) {
	for _, c := range []struct {
		name, desktop, take, release string
		releaseMethod                string
	}{
		{"session desktop", "/api/v1/sessions/s1/desktop", "/api/v1/sessions/s1/desktop/control", "/api/v1/sessions/s1/desktop/control", "DELETE"},
		{"bot computer", "/api/v1/bots/scout/computer/desktop", "/api/v1/bots/scout/computer/takeover", "/api/v1/bots/scout/computer/takeover/return", "POST"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newDesktopFixture(t, nil)
			servers := make(chan *standIn, 2)
			f.desk.stream = func(_ context.Context, in io.Reader, out io.Writer) error {
				s := &standIn{events: make(chan string, 64)}
				servers <- s
				return s.serve(in, out)
			}
			open := func(viewer string) (*wsClient, *standIn) {
				t.Helper()
				w, resp := f.openPath(t, c.desktop+"?viewer="+viewer, f.write, upgrade)
				if resp.StatusCode != http.StatusSwitchingProtocols {
					t.Fatal(resp.Status)
				}
				s := <-servers
				if _, p := w.recv(t); string(p) != "RFB 003.008\n" {
					t.Fatalf("greeting %q", p)
				}
				// The viewer asks for exclusive access; the daemon makes it
				// shared, so it never disconnects another viewer.
				w.send(2, []byte("RFB 003.008\n\x01\x00"))
				if e := s.next(t); e != "shared=1" {
					t.Fatalf("client init: %s", e)
				}
				return w, s
			}
			a, sa := open(viewerA)
			b, sb := open(viewerB)
			pointer := "\x05\x01\x00\x10\x00\x10"
			// Nobody holds the lease: input is dropped on both.
			for _, w := range []*wsClient{a, b} {
				w.send(2, []byte(rfbKey+pointer+rfbRefresh))
			}
			for _, s := range []*standIn{sa, sb} {
				if e := s.next(t); e != "update" {
					t.Fatalf("without the lease: %s", e)
				}
			}
			// A takes control: A's input passes, B's is still dropped.
			// (Both windows are the same token's; the lease is bound to
			// the window that asked, not to the person.)
			if code, body := f.do(t, "POST", c.take, f.write, `{"viewer":"`+viewerA+`"}`); code != 200 {
				t.Fatalf("take: %d %s", code, body)
			}
			b.send(2, []byte(rfbKey+pointer+rfbRefresh))
			if e := sb.next(t); e != "update" {
				t.Fatalf("the other viewer typed: %s", e)
			}
			a.send(2, []byte(rfbKey+pointer+rfbRefresh))
			for _, want := range []string{"key", "pointer", "update"} {
				if e := sa.next(t); e != want {
					t.Fatalf("holder: %s, want %s", e, want)
				}
			}
			// Handed back, A is view-only again.
			if code, body := f.do(t, c.releaseMethod, c.release, f.write, ""); code != 200 {
				t.Fatalf("release: %d %s", code, body)
			}
			a.send(2, []byte(rfbKey+rfbRefresh))
			if e := sa.next(t); e != "update" {
				t.Fatalf("after release: %s", e)
			}
			// Clipboard text is refused, which ends the view.
			b.send(2, []byte("\x06\x00\x00\x00\x00\x00\x00\x02hi"))
			for op := byte(2); op != 8; {
				op, _ = b.recv(t) // the screen's last bytes, then the close
			}
			select {
			case e := <-sb.events:
				t.Fatalf("the clipboard reached x11vnc: %s", e)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}
