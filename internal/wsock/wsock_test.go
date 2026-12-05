package wsock

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// client is a raw test client.
type client struct {
	c net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, url string, extra ...string) (*client, *http.Response) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	req := "GET / HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" + strings.Join(extra, "") + "\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &client{c: c, r: r}, resp
}

// frame encodes one masked client frame.
func clientFrame(b0 byte, payload []byte) []byte {
	h := []byte{b0, 0x80}
	switch n := len(payload); {
	case n <= 125:
		h[1] |= byte(n)
	case n <= 0xffff:
		h[1] |= 126
		h = binary.BigEndian.AppendUint16(h, uint16(n))
	default:
		h[1] |= 127
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	mask := []byte{1, 2, 3, 4}
	h = append(h, mask...)
	for i, b := range payload {
		h = append(h, b^mask[i%4])
	}
	return h
}

// readServer reads one unmasked server frame.
func (c *client) readServer(t *testing.T) (byte, []byte) {
	t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var h [2]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		t.Fatal(err)
	}
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		_, _ = io.ReadFull(c.r, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		_, _ = io.ReadFull(c.r, b[:])
		n = int(binary.BigEndian.Uint64(b[:]) & 0xffffff)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.r, p); err != nil {
		t.Fatal(err)
	}
	return h[0] & 0x0f, p
}

type result struct {
	got []byte
	err error
}

// serve accepts one WebSocket and bridges it to a buffer (client to
// server) and src (server to client).
func serve(t *testing.T, src io.Reader, ctx context.Context) (string, <-chan result) {
	t.Helper()
	res := make(chan result, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r, "binary")
		if err != nil {
			res <- result{err: err}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var got bytes.Buffer
		err = c.Bridge(ctx, &got, src)
		res <- result{got: got.Bytes(), err: err}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, res
}

func TestHandshakeAndBridge(t *testing.T) {
	pr, pw := io.Pipe()
	url, res := serve(t, pr, context.Background())
	c, resp := dial(t, url, "Sec-WebSocket-Protocol: chat, binary\r\n")
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" ||
		resp.Header.Get("Sec-WebSocket-Protocol") != "binary" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	// A fragmented message, a ping, then server data.
	_, _ = c.c.Write(clientFrame(opText, []byte("hel")))
	_, _ = c.c.Write(clientFrame(0x80|opContinuation, []byte("lo")))
	_, _ = c.c.Write(clientFrame(0x80|opPing, []byte("p")))
	if op, p := c.readServer(t); op != opPong || string(p) != "p" {
		t.Fatalf("pong: %x %q", op, p)
	}
	_, _ = c.c.Write(clientFrame(0x80|opPong, nil))
	go func() { _, _ = pw.Write(bytes.Repeat([]byte("w"), 70000)) }()
	total := 0
	for total < 70000 {
		op, p := c.readServer(t)
		if op != opBinary {
			t.Fatalf("op %x", op)
		}
		total += len(p)
	}
	big := bytes.Repeat([]byte("b"), 300)
	_, _ = c.c.Write(clientFrame(0x80|opBinary, big))
	_, _ = c.c.Write(clientFrame(0x80|opClose, []byte{0x03, 0xe8, 'b', 'y', 'e'}))
	if op, p := c.readServer(t); op != opClose || !bytes.Equal(p, []byte{0x03, 0xe8}) {
		t.Fatalf("close: %x %v", op, p)
	}
	r := <-res
	if r.err != nil || string(r.got) != "hello"+string(big) {
		t.Fatalf("%v %q", r.err, r.got)
	}
}

func TestSourceEndClosesTheSocket(t *testing.T) {
	url, res := serve(t, strings.NewReader("bye"), context.Background())
	c, _ := dial(t, url)
	if op, p := c.readServer(t); op != opBinary || string(p) != "bye" {
		t.Fatalf("%x %q", op, p)
	}
	if op, p := c.readServer(t); op != opClose || !bytes.Equal(p, []byte{0x03, 0xe8}) {
		t.Fatalf("%x %v", op, p)
	}
	if r := <-res; r.err != nil {
		t.Fatal(r.err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("relay broke") }

func TestSourceErrorIsReturned(t *testing.T) {
	url, res := serve(t, failingReader{}, context.Background())
	dial(t, url)
	if r := <-res; r.err == nil || !strings.Contains(r.err.Error(), "relay broke") {
		t.Fatal(r.err)
	}
}

func TestContextEndsTheBridge(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	pr, _ := io.Pipe()
	url, res := serve(t, pr, ctx)
	dial(t, url)
	cancel()
	if r := <-res; !errors.Is(r.err, context.Canceled) {
		t.Fatal(r.err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdin closed") }

func TestDestinationErrorIsReturned(t *testing.T) {
	res := make(chan error, 1)
	pr, _ := io.Pipe()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r)
		if err != nil {
			res <- err
			return
		}
		res <- c.Bridge(context.Background(), failingWriter{}, pr)
	}))
	defer srv.Close()
	c, resp := dial(t, srv.URL)
	if resp.Header.Get("Sec-WebSocket-Protocol") != "" {
		t.Fatal("no protocol was offered")
	}
	_, _ = c.c.Write(clientFrame(0x80|opBinary, []byte("x")))
	if err := <-res; err == nil || !strings.Contains(err.Error(), "stdin closed") {
		t.Fatal(err)
	}
}

func TestProtocolErrors(t *testing.T) {
	long := bytes.Repeat([]byte("x"), 126)
	for name, raw := range map[string][]byte{
		"unmasked":           {0x82, 0x01, 'x'},
		"reserved bits":      clientFrame(0xC2, []byte("x")),
		"long control":       clientFrame(0x80|opPing, long),
		"fragmented control": clientFrame(opPing, nil),
		"orphan continue":    clientFrame(0x80|opContinuation, []byte("x")),
		"unknown opcode":     clientFrame(0x83, nil),
		"interleaved":        append(clientFrame(opBinary, []byte("a")), clientFrame(0x80|opBinary, []byte("b"))...),
		"too big":            {0x82, 0xFF, 0, 0, 0, 0, 0, 0x20, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			pr, _ := io.Pipe()
			url, res := serve(t, pr, context.Background())
			c, _ := dial(t, url)
			_, _ = c.c.Write(raw)
			r := <-res
			if !errors.Is(r.err, ErrProtocol) && !errors.Is(r.err, ErrTooBig) {
				t.Fatalf("%v", r.err)
			}
		})
	}
}

func TestHandshakeRefusals(t *testing.T) {
	ok := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		return r
	}
	for name, mod := range map[string]func(*http.Request){
		"post":       func(r *http.Request) { r.Method = http.MethodPost },
		"no upgrade": func(r *http.Request) { r.Header.Del("Upgrade") },
		"version":    func(r *http.Request) { r.Header.Set("Sec-WebSocket-Version", "8") },
		"bad key":    func(r *http.Request) { r.Header.Set("Sec-WebSocket-Key", "!!") },
		"short key":  func(r *http.Request) { r.Header.Set("Sec-WebSocket-Key", "YWJj") },
		"no connect": func(r *http.Request) { r.Header.Set("Connection", "keep-alive") },
	} {
		r := ok()
		mod(r)
		if _, err := Accept(httptest.NewRecorder(), r); !errors.Is(err, ErrHandshake) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !IsUpgrade(ok()) {
		t.Fatal("IsUpgrade")
	}
	// A writer that cannot be hijacked.
	if _, err := Accept(httptest.NewRecorder(), ok()); err == nil || errors.Is(err, ErrHandshake) {
		t.Fatalf("hijack: %v", err)
	}
}

// brokenConn fails writes, so the handshake response cannot be sent.
type brokenConn struct{ net.Conn }

func (brokenConn) Write([]byte) (int, error) { return 0, errors.New("broken") }
func (brokenConn) Close() error              { return nil }

type hijacker struct {
	http.ResponseWriter
	conn net.Conn
	bufw *bufio.Writer
}

func (h hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, bufio.NewReadWriter(bufio.NewReader(strings.NewReader("")), h.bufw), nil
}

func TestHandshakeWriteFailure(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	conn := brokenConn{}
	// Flush fails when the buffer holds the response.
	if _, err := Accept(hijacker{httptest.NewRecorder(), conn, bufio.NewWriterSize(conn, 4096)}, r); err == nil {
		t.Fatal("flush")
	}
	// WriteString fails when the buffer is too small to hold it.
	if _, err := Accept(hijacker{httptest.NewRecorder(), conn, bufio.NewWriterSize(conn, 16)}, r); err == nil {
		t.Fatal("write")
	}
}

func TestReadFrameTruncated(t *testing.T) {
	full := clientFrame(0x80|opBinary, bytes.Repeat([]byte("x"), 70000))
	for _, n := range []int{0, 1, 3, 9, 12, 20} {
		if _, err := readFrame(bytes.NewReader(full[:n]), MaxPayload); err == nil {
			t.Errorf("%d bytes: no error", n)
		}
	}
	mid := clientFrame(0x80|opBinary, bytes.Repeat([]byte("x"), 200))
	if _, err := readFrame(bytes.NewReader(mid[:3]), MaxPayload); err == nil {
		t.Fatal("16-bit length truncated")
	}
	f, err := readFrame(bytes.NewReader(full), MaxPayload)
	if err != nil || len(f.payload) != 70000 || f.payload[0] != 'x' {
		t.Fatal(err)
	}
	var w bytes.Buffer
	if err := writeFrame(&w, opBinary, make([]byte, 70000)); err != nil || w.Len() != 70010 {
		t.Fatal(w.Len(), err)
	}
}

type closer struct{ net.Conn }

func (closer) Close() error { return nil }

func TestClose(t *testing.T) {
	c := &Conn{conn: closer{}}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func FuzzReadFrame(f *testing.F) {
	f.Add(clientFrame(0x82, []byte("hello")))
	f.Add(clientFrame(0x81, bytes.Repeat([]byte("a"), 200)))
	f.Add([]byte{0x89, 0x80, 1, 2, 3, 4})
	f.Add([]byte{0x82, 0xFF, 0, 0, 0, 0, 0, 0, 0, 1, 1, 2, 3, 4, 9})
	f.Fuzz(func(t *testing.T, data []byte) {
		fr, err := readFrame(bytes.NewReader(data), 4096)
		if err != nil {
			return
		}
		if len(fr.payload) > 4096 || (fr.op >= opClose && (len(fr.payload) > 125 || !fr.fin)) {
			t.Fatalf("accepted an invalid frame: %+v", fr)
		}
	})
}
