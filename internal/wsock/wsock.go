// Package wsock is a minimal RFC 6455 WebSocket server. It carries one
// byte stream each way, which is all the session desktop viewer needs
// (ADR 0049), without a dependency. Frames from the client are untrusted
// input: readFrame is fuzzed.
package wsock

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // RFC 6455 fixes SHA-1 for the handshake; it is not used for security
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// MaxPayload bounds one frame from the client.
const MaxPayload = 1 << 20

// handshakeGUID is RFC 6455's fixed accept-key suffix.
const handshakeGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// Errors.
var (
	// ErrHandshake reports a request that is not a WebSocket upgrade.
	ErrHandshake = errors.New("wsock: not a WebSocket handshake")
	// ErrProtocol reports a frame that breaks RFC 6455.
	ErrProtocol = errors.New("wsock: protocol error")
	// ErrTooBig reports a frame over MaxPayload.
	ErrTooBig = errors.New("wsock: frame too large")
	errClosed = errors.New("wsock: closed by the peer")
)

// closeWait is how long a closing side waits for its close frame to be
// written before it drops the connection.
var closeWait = time.Second

// Conn is an accepted WebSocket connection.
type Conn struct {
	conn net.Conn
	r    *bufio.Reader
	// Protocol is the subprotocol chosen from the client's offer, or "".
	Protocol string
}

// IsUpgrade reports whether r asks for a WebSocket.
func IsUpgrade(r *http.Request) bool {
	return headerHas(r.Header, "Connection", "upgrade") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// Accept completes the handshake of r and takes over its connection. The
// first of protocols the client also offers is chosen. On an error
// nothing has been written to w.
func Accept(w http.ResponseWriter, r *http.Request, protocols ...string) (*Conn, error) {
	if r.Method != http.MethodGet || !IsUpgrade(r) || r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, ErrHandshake
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 16 {
		return nil, ErrHandshake
	}
	chosen := ""
	for _, p := range protocols {
		if headerHas(r.Header, "Sec-WebSocket-Protocol", p) {
			chosen = p
			break
		}
	}
	c, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, fmt.Errorf("wsock: %w", err)
	}
	sum := sha1.Sum([]byte(key + handshakeGUID)) //nolint:gosec // see the import
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n"
	if chosen != "" {
		resp += "Sec-WebSocket-Protocol: " + chosen + "\r\n"
	}
	if _, err := brw.WriteString(resp + "\r\n"); err != nil {
		_ = c.Close()
		return nil, err
	}
	if err := brw.Flush(); err != nil {
		_ = c.Close()
		return nil, err
	}
	// The handshake's deadlines no longer apply to a long-lived stream.
	_ = c.SetDeadline(time.Time{})
	return &Conn{conn: c, r: brw.Reader, Protocol: chosen}, nil
}

// headerHas reports whether the comma-separated header name lists token.
func headerHas(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

type frame struct {
	fin     bool
	op      byte
	payload []byte
}

// readFrame reads one client frame: masked, without reserved bits, a
// control frame unfragmented and at most 125 bytes, and at most max bytes.
func readFrame(r io.Reader, max int64) (frame, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return frame{}, err
	}
	f := frame{fin: h[0]&0x80 != 0, op: h[0] & 0x0f}
	if h[0]&0x70 != 0 || h[1]&0x80 == 0 {
		return frame{}, ErrProtocol
	}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return frame{}, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return frame{}, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if f.op >= opClose && (!f.fin || n > 125) {
		return frame{}, ErrProtocol
	}
	if n > uint64(max) { //nolint:gosec // max is a small positive bound
		return frame{}, ErrTooBig
	}
	var mask [4]byte
	if _, err := io.ReadFull(r, mask[:]); err != nil {
		return frame{}, err
	}
	f.payload = make([]byte, n)
	if _, err := io.ReadFull(r, f.payload); err != nil {
		return frame{}, err
	}
	for i := range f.payload {
		f.payload[i] ^= mask[i%4]
	}
	return f, nil
}

// writeFrame writes one unmasked, unfragmented server frame.
func writeFrame(w io.Writer, op byte, payload []byte) error {
	h := []byte{0x80 | op, 0}
	switch n := len(payload); {
	case n <= 125:
		h[1] = byte(n)
	case n <= 0xffff:
		h[1] = 126
		h = binary.BigEndian.AppendUint16(h, uint16(n))
	default:
		h[1] = 127
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	_, err := w.Write(append(h, payload...))
	return err
}

// Bridge copies the payload of the client's data messages to dst and the
// bytes read from src to the client, as binary messages, until either
// side ends or ctx is done. It answers pings, closes the connection, and
// returns nil when either side ended cleanly. One goroutine writes to the
// connection; the others hand it frames.
func (c *Conn) Bridge(ctx context.Context, dst io.Writer, src io.Reader) error {
	out := make(chan frame, 16)
	done := make(chan struct{})
	written := make(chan error, 1)
	go func() {
		for {
			select {
			case f := <-out:
				if err := writeFrame(c.conn, f.op, f.payload); err != nil || f.op == opClose {
					written <- err
					return
				}
			case <-done:
				return
			}
		}
	}()
	send := func(f frame) bool {
		select {
		case out <- f:
			return true
		case <-done:
			return false
		}
	}
	srcDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 && !send(frame{op: opBinary, payload: append([]byte(nil), buf[:n]...)}) {
				return
			}
			if err != nil {
				srcDone <- err
				return
			}
		}
	}()
	readDone := make(chan error, 1)
	go func() { readDone <- c.readLoop(dst, send) }()

	var err error
	select {
	case err = <-readDone:
		if errors.Is(err, errClosed) {
			waitWritten(written)
			err = nil
		}
	case err = <-srcDone:
		send(frame{op: opClose, payload: []byte{0x03, 0xe8}}) // 1000, normal closure
		waitWritten(written)
		if errors.Is(err, io.EOF) {
			err = nil
		}
	case err = <-written:
	case <-ctx.Done():
		err = ctx.Err()
	}
	close(done)
	_ = c.conn.Close()
	return err
}

// waitWritten waits for the writer to send the close frame. Its error
// does not matter: the connection is dropped either way.
func waitWritten(written <-chan error) {
	select {
	case err := <-written:
		_ = err
	case <-time.After(closeWait):
	}
}

// readLoop handles the client's frames until it closes or breaks the
// protocol.
func (c *Conn) readLoop(dst io.Writer, send func(frame) bool) error {
	inMessage := false
	for {
		f, err := readFrame(c.r, MaxPayload)
		if err != nil {
			return err
		}
		switch f.op {
		case opText, opBinary, opContinuation:
			if (f.op == opContinuation) != inMessage {
				return ErrProtocol
			}
			inMessage = !f.fin
			if _, err := dst.Write(f.payload); err != nil {
				return err
			}
		case opPing:
			if !send(frame{op: opPong, payload: f.payload}) {
				return errClosed
			}
		case opPong:
		case opClose:
			echo := f.payload
			if len(echo) > 2 {
				echo = echo[:2]
			}
			send(frame{op: opClose, payload: echo})
			return errClosed
		default:
			return ErrProtocol
		}
	}
}

// Close drops the connection without a closing handshake.
func (c *Conn) Close() error { return c.conn.Close() }
