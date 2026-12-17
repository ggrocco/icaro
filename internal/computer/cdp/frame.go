// Package cdp is Ícaro's small Chrome DevTools Protocol client (ADR 0054).
// It speaks CDP's JSON messages over the computer bridge's framed stdio,
// with no WebSocket, and implements only the methods the browser tools
// need. Everything it reads comes from a computer, which runs the open
// web, so it is decoded strictly and bounded.
package cdp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// MaxFrame bounds one frame. A screenshot of a large viewport is the
// biggest message the tools ask for.
const MaxFrame = 64 << 20

// ErrFrameTooLarge is a frame over MaxFrame.
var ErrFrameTooLarge = errors.New("cdp: frame too large")

// WriteFrame writes p as one frame: a 4-byte big-endian length, then p.
func WriteFrame(w io.Writer, p []byte) error {
	if len(p) > MaxFrame {
		return ErrFrameTooLarge
	}
	buf := make([]byte, 4+len(p))
	binary.BigEndian.PutUint32(buf, uint32(len(p))) //nolint:gosec // bounded by MaxFrame above
	copy(buf[4:], p)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one frame. A clean end before a frame starts is io.EOF;
// an end inside one is io.ErrUnexpectedEOF.
func ReadFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return nil, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return p, nil
}
