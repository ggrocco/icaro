package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// ErrClosed is a call on a client whose connection is gone.
var ErrClosed = errors.New("cdp: connection closed")

// ErrMethod is a method the client does not send.
var ErrMethod = errors.New("cdp: method not allowed")

// maxQueued bounds the events waiting for the reader. A computer that
// floods events past it loses its connection rather than the daemon's
// memory.
const maxQueued = 8192

// Event is a CDP event; SessionID names the tab session it came from.
type Event struct {
	Method    string
	SessionID string
	Params    json.RawMessage
}

// Client sends commands over one connection and delivers events in the
// order they arrived. A goroutine owns the pending calls, the frames not
// yet written and the event queue; another owns the connection's write
// side. Callers talk to them over channels. Callers must read Events.
type Client struct {
	conn    io.ReadWriteCloser
	next    atomic.Int64
	reqs    chan pending
	forget  chan int64
	writes  chan []byte
	events  chan Event
	flushes chan chan struct{}
	closing chan struct{}
	done    chan struct{}
	once    sync.Once
	err     error // set before done closes
}

type pending struct {
	id    int64
	frame []byte
	reply chan Message
}

// NewClient starts a client on conn, which it owns and closes.
func NewClient(conn io.ReadWriteCloser) *Client {
	c := &Client{
		conn:    conn,
		reqs:    make(chan pending),
		forget:  make(chan int64),
		writes:  make(chan []byte),
		events:  make(chan Event),
		flushes: make(chan chan struct{}),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
	}
	frames := make(chan Message)
	failed := make(chan error, 2)
	go c.read(frames, failed)
	go c.write(failed)
	go c.loop(frames, failed)
	return c
}

// Events delivers events until the connection is gone, then closes.
func (c *Client) Events() <-chan Event { return c.events }

// Done is closed when the connection is gone; Err then says why.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the connection ended, nil before.
func (c *Client) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Flush returns once every event that arrived before it has been taken
// from Events. A call's answer can reach its caller while events that
// came ahead of it on the connection still wait in the queue; a caller
// that flushes, then asks the reader of Events, sees their effects.
func (c *Client) Flush(ctx context.Context) error {
	done := make(chan struct{})
	// The loop never blocks, so only its end stops it taking the flush.
	select {
	case c.flushes <- done:
	case <-c.done:
		return ErrClosed
	}
	select {
	case <-done:
		return nil
	case <-c.done:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close ends the connection; pending calls fail with ErrClosed.
func (c *Client) Close() error {
	c.once.Do(func() { close(c.closing) })
	<-c.done
	return nil
}

// Call sends method with params to the browser (sessionID "") or to a
// tab's session, waits for the response and decodes its result into
// result when that is not nil. A CDP error comes back as *Error.
func (c *Client) Call(ctx context.Context, sessionID, method string, params, result any) error {
	if !Allowed(method) {
		return fmt.Errorf("%w: %s", ErrMethod, method)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	id := c.next.Add(1)
	// Cannot fail: raw is what json.Marshal just produced.
	frame, _ := json.Marshal(Message{ID: id, Method: method, SessionID: sessionID, Params: raw})
	reply := make(chan Message, 1)
	select {
	case c.reqs <- pending{id: id, frame: frame, reply: reply}:
	case <-c.done:
		return c.closedErr()
	}
	// A bridge that stops reading leaves the frame queued; the caller
	// gives up with its context, and the frame is never sent late.
	select {
	case m := <-reply:
		if m.Error != nil {
			return m.Error
		}
		if result == nil {
			return nil
		}
		if err := json.Unmarshal(m.Result, result); err != nil {
			return fmt.Errorf("cdp: %s result: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		c.drop(id)
		return ctx.Err()
	case <-c.done:
		return c.closedErr()
	}
}

// drop forgets a call whose caller stopped waiting, and its frame if it
// is not written yet.
func (c *Client) drop(id int64) {
	select {
	case c.forget <- id:
	case <-c.done:
	}
}

func (c *Client) closedErr() error {
	if c.err != nil && !errors.Is(c.err, ErrClosed) {
		return fmt.Errorf("%w: %v", ErrClosed, c.err)
	}
	return ErrClosed
}

// read decodes frames until the connection fails.
func (c *Client) read(frames chan<- Message, failed chan<- error) {
	for {
		b, err := ReadFrame(c.conn)
		if err != nil {
			failed <- err
			return
		}
		m, err := Decode(b)
		if err != nil {
			failed <- err
			return
		}
		select {
		case frames <- m:
		case <-c.done:
			return
		}
	}
}

// write sends the frames the loop hands over, in order.
func (c *Client) write(failed chan<- error) {
	for {
		select {
		case frame := <-c.writes:
			if err := WriteFrame(c.conn, frame); err != nil {
				failed <- err
				return
			}
		case <-c.done:
			return
		}
	}
}

// loop owns the pending calls, the outbox and the event queue.
func (c *Client) loop(frames <-chan Message, failed <-chan error) {
	calls := map[int64]chan Message{}
	var outbox []pending
	var queue []Event
	// A flush waits until taken reaches the count of events that had
	// arrived when it came.
	type flush struct {
		at   int64
		done chan struct{}
	}
	var flushes []flush
	var arrived, taken int64
	end := func(err error) {
		c.err = err
		_ = c.conn.Close()
		close(c.done)
		close(c.events)
	}
	for {
		var out chan<- Event
		var head Event
		if len(queue) > 0 {
			out, head = c.events, queue[0]
		}
		var writes chan<- []byte
		var frame []byte
		if len(outbox) > 0 {
			writes, frame = c.writes, outbox[0].frame
		}
		select {
		case p := <-c.reqs:
			calls[p.id] = p.reply
			outbox = append(outbox, p)
		case writes <- frame:
			outbox[0] = pending{}
			outbox = outbox[1:]
		case id := <-c.forget:
			delete(calls, id)
			for i, p := range outbox {
				if p.id == id {
					outbox = append(outbox[:i], outbox[i+1:]...)
					break
				}
			}
		case m := <-frames:
			if m.IsResponse() {
				if reply, ok := calls[m.ID]; ok {
					reply <- m
					delete(calls, m.ID)
				}
				continue
			}
			if len(queue) >= maxQueued {
				end(errors.New("cdp: too many unread events"))
				return
			}
			queue = append(queue, Event{Method: m.Method, SessionID: m.SessionID, Params: m.Params})
			arrived++
		case done := <-c.flushes:
			if taken == arrived {
				close(done)
				continue
			}
			flushes = append(flushes, flush{at: arrived, done: done})
		case out <- head:
			queue[0] = Event{}
			queue = queue[1:]
			taken++
			for len(flushes) > 0 && flushes[0].at <= taken {
				close(flushes[0].done)
				flushes = flushes[1:]
			}
		case err := <-failed:
			end(err)
			return
		case <-c.closing:
			end(ErrClosed)
			return
		}
	}
}
