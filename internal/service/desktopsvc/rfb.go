package desktopsvc

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// The viewer filter (ADR 0056): the relay parses the client's side of the
// RFB protocol (RFC 6143) between a viewer and the desktop's x11vnc, so
// "view-only" is the daemon's rule, not the browser's. It passes the
// handshake and the messages that only shape the picture, passes key and
// pointer events only while the connection holds the control lease, and
// closes the connection on anything else: the clipboard, and every message
// type it does not know, whose length it could not tell.

// Control is what the filter asks of the control lease for one viewer
// connection.
type Control interface {
	// Controls reports whether the connection holds the lease now.
	Controls() bool
	// Input records that the connection's input passed, which postpones
	// the lease's expiry.
	Input()
}

// ErrRefused is a client message the relay refuses; it closes the
// connection.
var ErrRefused = errors.New("refused")

// Client message types the filter knows (RFC 6143 §7.5).
const (
	msgSetPixelFormat    = 0
	msgSetEncodings      = 2
	msgFramebufferUpdate = 3
	msgKeyEvent          = 4
	msgPointerEvent      = 5
	msgClientCutText     = 6
)

// securityNone is the only security type a viewer may choose: x11vnc runs
// with -nopw behind the daemon's authenticated WebSocket.
const securityNone = 1

// FilterRFB copies the client side of an RFB connection from src to dst
// until src ends, which returns nil at a message boundary. Only whole
// messages are written. It returns ErrRefused for a message the relay
// refuses, io.ErrUnexpectedEOF for a stream cut inside a message, and
// dst's error when a write fails.
func FilterRFB(dst io.Writer, src io.Reader, c Control) (err error) {
	r, w := bufio.NewReader(src), bufio.NewWriter(dst)
	defer func() {
		if errors.Is(err, io.EOF) {
			err = nil // the stream ended between messages
		}
		if ferr := w.Flush(); err == nil {
			err = ferr
		}
	}()
	if err := handshake(r, w); err != nil {
		return err
	}
	buf := make([]byte, 20)
	for {
		if r.Buffered() == 0 {
			if err := w.Flush(); err != nil {
				return err
			}
		}
		t, err := r.ReadByte()
		if err != nil {
			return err
		}
		switch t {
		case msgSetPixelFormat:
			err = pass(r, w, buf[:20], t)
		case msgFramebufferUpdate:
			err = pass(r, w, buf[:10], t)
		case msgSetEncodings:
			err = setEncodings(r, w)
		case msgKeyEvent, msgPointerEvent:
			n := 8
			if t == msgPointerEvent {
				n = 6
			}
			buf[0] = t
			if _, err := io.ReadFull(r, buf[1:n]); err != nil {
				return cut(err)
			}
			if c.Controls() {
				c.Input()
				_, err = w.Write(buf[:n])
			}
		case msgClientCutText:
			return fmt.Errorf("%w: the clipboard does not cross the relay", ErrRefused)
		default:
			return fmt.Errorf("%w: unknown client message type %d", ErrRefused, t)
		}
		if err != nil {
			return err
		}
	}
}

// handshake passes the client's protocol version, security type and
// ClientInit, the last always asking for a shared session so one viewer
// cannot disconnect the others.
func handshake(r *bufio.Reader, w *bufio.Writer) error {
	v := make([]byte, 12)
	if _, err := io.ReadFull(r, v); err != nil {
		return err // io.EOF when the viewer sent nothing
	}
	version := string(v)
	switch version {
	case "RFB 003.003\n", "RFB 003.007\n", "RFB 003.008\n":
	default:
		return fmt.Errorf("%w: unsupported protocol version %q", ErrRefused, version)
	}
	if _, err := w.Write(v); err != nil {
		return err
	}
	if version != "RFB 003.003\n" {
		// 3.3 lets the server choose; 3.7 and 3.8 send the client's choice.
		if err := w.Flush(); err != nil {
			return err
		}
		s, err := r.ReadByte()
		if err != nil {
			return err
		}
		if s != securityNone {
			return fmt.Errorf("%w: security type %d", ErrRefused, s)
		}
		if err := w.WriteByte(s); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if _, err := r.ReadByte(); err != nil {
		return err
	}
	return w.WriteByte(1) // shared
}

// pass copies a fixed-size message of type t into buf and on to w.
func pass(r *bufio.Reader, w *bufio.Writer, buf []byte, t byte) error {
	buf[0] = t
	if _, err := io.ReadFull(r, buf[1:]); err != nil {
		return cut(err)
	}
	_, err := w.Write(buf)
	return err
}

// setEncodings passes a SetEncodings message with only the encodings the
// relay knows to change nothing but how the server draws: an extension
// the server confirms may let the client send messages the filter refuses,
// or change a message's length (extended mouse buttons), so it is not
// offered.
func setEncodings(r *bufio.Reader, w *bufio.Writer) error {
	var head [3]byte // padding, count
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return cut(err)
	}
	n := int(binary.BigEndian.Uint16(head[1:]))
	in := make([]byte, 4*n)
	if _, err := io.ReadFull(r, in); err != nil {
		return cut(err)
	}
	out := make([]byte, 4, 4+len(in))
	out[0] = msgSetEncodings
	var kept uint16
	for i := 0; i < len(in); i += 4 {
		e := int32(binary.BigEndian.Uint32(in[i:])) //nolint:gosec // G115: encodings are signed 32-bit numbers (RFC 6143 7.5.2)
		if drawingEncoding(e) {
			out = append(out, in[i:i+4]...)
			kept++
		}
	}
	binary.BigEndian.PutUint16(out[2:], kept)
	_, err := w.Write(out)
	return err
}

// drawingEncoding reports whether encoding e only shapes what the server
// sends: a framebuffer encoding, or a pseudo-encoding for quality,
// compression, the desktop's size and name, the cursor or keyboard LEDs.
func drawingEncoding(e int32) bool {
	if e >= -32 && e <= -23 || e >= -256 && e <= -247 {
		return true // quality and compression levels
	}
	switch e {
	case 0, // Raw
		1,          // CopyRect
		2,          // RRE
		4,          // CoRRE
		5,          // Hextile
		6,          // Zlib
		7,          // Tight
		8,          // ZlibHex
		16,         // ZRLE
		21,         // JPEG
		50,         // H.264
		-223,       // DesktopSize
		-224,       // LastRect
		-239,       // Cursor
		-240,       // XCursor
		-260,       // TightPNG
		-261,       // QEMU LED state
		-307,       // DesktopName
		0x574d5664, // VMware cursor
		0x574d5668: // VMware LED state
		return true
	}
	return false
}

// cut turns an end of the stream inside a message into
// io.ErrUnexpectedEOF.
func cut(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
