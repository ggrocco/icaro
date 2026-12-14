package cdp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeBrowser answers frames on conn with answer; nil sends nothing.
func fakeBrowser(t *testing.T, conn net.Conn, answer func(Message) [][]byte) {
	t.Helper()
	go func() {
		for {
			b, err := ReadFrame(conn)
			if err != nil {
				return
			}
			var m Message
			if err := json.Unmarshal(b, &m); err != nil {
				return
			}
			for _, out := range answer(m) {
				if WriteFrame(conn, out) != nil {
					return
				}
			}
		}
	}()
}

func TestClientCallsAndEvents(t *testing.T) {
	a, b := net.Pipe()
	c := NewClient(a)
	defer func() { _ = c.Close() }()
	seen := make(chan Message, 8)
	fakeBrowser(t, b, func(m Message) [][]byte {
		seen <- m
		switch m.Method {
		case "Target.createTarget":
			// An event first, then the answer.
			return [][]byte{[]byte(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"T1"}}}`),
				[]byte(`{"id":` + itoa(m.ID) + `,"result":{"targetId":"T1"}}`)}
		case "DOM.getBoxModel":
			return [][]byte{[]byte(`{"id":` + itoa(m.ID) + `,"error":{"code":-32000,"message":"Could not compute box model."}}`)}
		case "Page.enable":
			// An answer to nobody is ignored.
			return [][]byte{[]byte(`{"id":999,"result":{}}`), []byte(`{"id":` + itoa(m.ID) + `,"result":{}}`)}
		}
		return nil
	})
	ctx := context.Background()

	var got struct{ TargetID string }
	if err := c.Call(ctx, "", "Target.createTarget", map[string]string{"url": "about:blank"}, &got); err != nil || got.TargetID != "T1" {
		t.Fatalf("%+v %v", got, err)
	}
	if m := <-seen; m.ID != 1 || string(m.Params) != `{"url":"about:blank"}` || m.SessionID != "" {
		t.Fatalf("sent %+v", m)
	}
	ev := <-c.Events()
	if ev.Method != "Target.targetCreated" || !strings.Contains(string(ev.Params), "T1") {
		t.Fatalf("event %+v", ev)
	}

	var cdpErr *Error
	if err := c.Call(ctx, "S1", "DOM.getBoxModel", nil, nil); !errors.As(err, &cdpErr) || cdpErr.Code != -32000 {
		t.Fatalf("a CDP error: %v", err)
	}
	if m := <-seen; m.SessionID != "S1" || m.Params != nil {
		t.Fatalf("sent %+v", m)
	}
	if err := c.Call(ctx, "S1", "Page.enable", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	<-seen
	if err := c.Call(ctx, "", "Runtime.evaluate", nil, nil); !errors.Is(err, ErrMethod) {
		t.Fatalf("a method outside the list is refused before it is sent: %v", err)
	}
	if err := c.Call(ctx, "", "Page.navigate", func() {}, nil); err == nil {
		t.Fatal("params that do not marshal")
	}
	if c.Err() != nil {
		t.Fatal(c.Err())
	}
	_ = c.Close()
	if err := c.Call(ctx, "", "Page.enable", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("after close: %v", err)
	}
	if !errors.Is(c.Err(), ErrClosed) {
		t.Fatal(c.Err())
	}
	if _, ok := <-c.Events(); ok {
		t.Fatal("events close with the connection")
	}
}

func TestClientResultMismatch(t *testing.T) {
	a, b := net.Pipe()
	c := NewClient(a)
	defer func() { _ = c.Close() }()
	fakeBrowser(t, b, func(m Message) [][]byte { return [][]byte{[]byte(`{"id":` + itoa(m.ID) + `,"result":{"targetId":5}}`)} })
	var got struct{ TargetID string }
	if err := c.Call(context.Background(), "", "Target.createTarget", nil, &got); err == nil || !strings.Contains(err.Error(), "Target.createTarget result") {
		t.Fatalf("a result of the wrong shape: %v", err)
	}
}

func TestClientCancelAndLoss(t *testing.T) {
	a, b := net.Pipe()
	c := NewClient(a)
	sent := make(chan Message, 4)
	fakeBrowser(t, b, func(m Message) [][]byte { sent <- m; return nil })

	// A caller that stops waiting is forgotten; a late answer is ignored.
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- c.Call(ctx, "", "Page.reload", nil, nil) }()
	m := <-sent
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	if err := WriteFrame(b, []byte(`{"id":`+itoa(m.ID)+`,"result":{}}`)); err != nil {
		t.Fatal(err)
	}

	// A call in flight when the connection breaks fails with ErrClosed.
	go func() { errc <- c.Call(context.Background(), "", "Page.reload", nil, nil) }()
	<-sent
	_ = b.Close()
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Fatalf("lost: %v", err)
	}
	<-c.Done()
	if !errors.Is(c.Err(), io.EOF) && !errors.Is(c.Err(), io.ErrClosedPipe) {
		t.Fatalf("why: %v", c.Err())
	}
	_ = c.Close()

}

func TestClientStuckBridge(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	c := NewClient(a)
	defer func() { _ = c.Close() }()
	done, stop := context.WithCancel(context.Background())
	stop()
	if err := c.Call(done, "", "Page.reload", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a dead context fails before anything is sent: %v", err)
	}

	// Nobody reads the bridge: the first frame blocks in the writer, the
	// second waits in the outbox, and its caller gives up.
	first := make(chan error, 1)
	go func() { first <- c.Call(context.Background(), "", "Page.reload", nil, nil) }()
	// One byte read proves the writer holds the first frame.
	var hdr [4]byte
	if _, err := io.ReadFull(b, hdr[:1]); err != nil {
		t.Fatal(err)
	}
	short, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelShort()
	if err := c.Call(short, "", "Page.navigate", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stuck bridge: %v", err)
	}
	// The bridge reads again: the first frame completes, and the
	// abandoned one is never sent late.
	if _, err := io.ReadFull(b, hdr[1:]); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint32(hdr[:]))
	if _, err := io.ReadFull(b, body); err != nil {
		t.Fatal(err)
	}
	var m1 Message
	if err := json.Unmarshal(body, &m1); err != nil || m1.Method != "Page.reload" {
		t.Fatalf("the first frame: %s", body)
	}
	if err := WriteFrame(b, []byte(`{"id":`+itoa(m1.ID)+`,"result":{}}`)); err != nil {
		t.Fatal(err)
	}
	sent := make(chan Message, 4)
	fakeBrowser(t, b, func(m Message) [][]byte {
		sent <- m
		return [][]byte{[]byte(`{"id":` + itoa(m.ID) + `,"result":{}}`)}
	})
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := c.Call(context.Background(), "", "Page.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	if m2 := <-sent; m2.Method != "Page.enable" {
		t.Fatalf("sent %s after the first frame", m2.Method)
	}
}

// brokenWriter reads nothing until closed and fails every write.
type brokenWriter struct{ closed chan struct{} }

func (w brokenWriter) Read([]byte) (int, error)  { <-w.closed; return 0, io.EOF }
func (w brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (w brokenWriter) Close() error {
	select {
	case <-w.closed:
	default:
		close(w.closed)
	}
	return nil
}

func TestClientWriteFailure(t *testing.T) {
	c := NewClient(brokenWriter{closed: make(chan struct{})})
	if err := c.Call(context.Background(), "", "Page.enable", nil, nil); !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("a failed write ends the connection: %v", err)
	}
	if err := c.Close(); err != nil || c.Err() == nil {
		t.Fatal(err, c.Err())
	}
}

func TestClientRefusesBadInput(t *testing.T) {
	for name, send := range map[string]func(net.Conn){
		"malformed": func(b net.Conn) { _ = WriteFrame(b, []byte(`{"id":1}`)) },
		"flood": func(b net.Conn) {
			for i := 0; i <= maxQueued; i++ {
				if WriteFrame(b, []byte(`{"method":"Page.frameNavigated","params":{}}`)) != nil {
					return
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := net.Pipe()
			defer func() { _ = b.Close() }()
			c := NewClient(a)
			go send(b)
			select {
			case <-c.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the client kept a misbehaving connection")
			}
			if c.Err() == nil {
				t.Fatal("no reason")
			}
		})
	}
}

// TestClientFlush: a call's answer can overtake events queued ahead of
// it; a flush waits until the reader has taken them.
func TestClientFlush(t *testing.T) {
	a, b := net.Pipe()
	c := NewClient(a)
	defer func() { _ = c.Close() }()
	fakeBrowser(t, b, func(m Message) [][]byte {
		return [][]byte{[]byte(`{"method":"Page.frameStartedLoading","params":{}}`), []byte(`{"method":"Page.frameNavigated","params":{}}`),
			[]byte(`{"id":` + itoa(m.ID) + `,"result":{}}`)}
	})
	ctx := context.Background()
	if err := c.Flush(ctx); err != nil {
		t.Fatalf("nothing queued: %v", err)
	}
	if err := c.Call(ctx, "", "Page.reload", nil, nil); err != nil {
		t.Fatal(err)
	}
	flushed := make(chan error, 1)
	go func() { flushed <- c.Flush(ctx) }()
	for _, want := range []string{"Page.frameStartedLoading", "Page.frameNavigated"} {
		select {
		case err := <-flushed:
			t.Fatalf("flushed before %s was taken: %v", want, err)
		case <-time.After(20 * time.Millisecond):
		}
		if ev := <-c.Events(); ev.Method != want {
			t.Fatalf("event %s, want %s", ev.Method, want)
		}
	}
	if err := <-flushed; err != nil {
		t.Fatal(err)
	}

	// A flush ends with its context or the connection.
	if err := c.Call(ctx, "", "Page.reload", nil, nil); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := c.Flush(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unread events: %v", err)
	}
	go func() { flushed <- c.Flush(ctx) }()
	time.Sleep(20 * time.Millisecond)
	_ = c.Close()
	if err := <-flushed; !errors.Is(err, ErrClosed) {
		t.Fatalf("closed while waiting: %v", err)
	}
	if err := c.Flush(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
