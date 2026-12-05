package api

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func (f *fakeDesktops) DesktopStream(ctx context.Context, _ string, in io.Reader, out io.Writer) error {
	return f.stream(ctx, in, out)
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
	RegisterDesktop(s, desktopsvc.New(f.desk, audit))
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

// open sends a desktop handshake and returns the response.
func (f *desktopFixture) open(t *testing.T, id, tok string, headers ...string) (*wsClient, *http.Response) {
	t.Helper()
	u := strings.TrimPrefix(f.srv.URL, "http://")
	c, err := net.Dial("tcp", u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	req := "GET /api/v1/sessions/" + id + "/desktop HTTP/1.1\r\nHost: " + u + "\r\nAuthorization: Bearer " + tok + "\r\n" +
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
	c.send(2, []byte("key"))
	c.send(8, []byte{0x03, 0xe8})
	if op, _ := c.recv(t); op != 8 {
		t.Fatalf("close: %x", op)
	}
	if s := <-got; s != "key" {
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
