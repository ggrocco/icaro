package webauthn

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// The CBOR subset WebAuthn needs (RFC 8949): unsigned and negative
// integers, byte and text strings, arrays, maps with integer or text keys,
// and the simple values false, true and null. Definite lengths only; tags,
// floats and indefinite lengths are refused. The input is untrusted, so
// nesting and container sizes are capped and no length is trusted beyond
// the bytes that remain.
const (
	maxDepth = 16
	maxItems = 1024
)

// errCBOR wraps every decoding failure.
var errCBOR = errors.New("cbor")

// Decode decodes exactly one CBOR item that fills b.
func Decode(b []byte) (any, error) {
	v, n, err := DecodePrefix(b)
	if err != nil {
		return nil, err
	}
	if n != len(b) {
		return nil, fmt.Errorf("%w: %d trailing bytes", errCBOR, len(b)-n)
	}
	return v, nil
}

// DecodePrefix decodes one CBOR item at the start of b and returns it with
// the number of bytes it took.
func DecodePrefix(b []byte) (any, int, error) {
	d := &decoder{b: b}
	v, err := d.item(0)
	if err != nil {
		return nil, 0, err
	}
	return v, d.off, nil
}

type decoder struct {
	b   []byte
	off int
}

func (d *decoder) fail(format string, a ...any) error {
	return fmt.Errorf("%w: offset %d: %s", errCBOR, d.off, fmt.Sprintf(format, a...))
}

// head reads an item's initial byte and argument.
func (d *decoder) head() (major, info byte, arg uint64, err error) {
	if d.off >= len(d.b) {
		return 0, 0, 0, d.fail("unexpected end")
	}
	ib := d.b[d.off]
	d.off++
	major, info = ib>>5, ib&0x1f
	switch {
	case info < 24:
		return major, info, uint64(info), nil
	case info <= 27:
		n := 1 << (info - 24)
		if len(d.b)-d.off < n {
			return 0, 0, 0, d.fail("unexpected end")
		}
		p := d.b[d.off : d.off+n]
		d.off += n
		switch n {
		case 1:
			arg = uint64(p[0])
		case 2:
			arg = uint64(binary.BigEndian.Uint16(p))
		case 4:
			arg = uint64(binary.BigEndian.Uint32(p))
		default:
			arg = binary.BigEndian.Uint64(p)
		}
		return major, info, arg, nil
	case info == 31:
		return 0, 0, 0, d.fail("indefinite length not supported")
	}
	return 0, 0, 0, d.fail("reserved additional information %d", info)
}

func (d *decoder) item(depth int) (any, error) {
	if depth > maxDepth {
		return nil, d.fail("nested too deeply")
	}
	major, info, arg, err := d.head()
	if err != nil {
		return nil, err
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return nil, d.fail("integer overflows int64")
		}
		return int64(arg), nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, d.fail("integer overflows int64")
		}
		return -1 - int64(arg), nil
	case 2, 3:
		if arg > d.left() {
			return nil, d.fail("string longer than input")
		}
		n := int(arg) //nolint:gosec // G115: arg is at most the input's length, checked above
		s := d.b[d.off : d.off+n]
		d.off += n
		if major == 3 {
			return string(s), nil
		}
		return append([]byte(nil), s...), nil
	case 4:
		if arg > maxItems || arg > d.left() {
			return nil, d.fail("array too long")
		}
		n := int(arg) //nolint:gosec // G115: arg is at most maxItems, checked above
		out := make([]any, 0, n)
		for range n {
			v, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 5:
		if arg > maxItems || arg*2 > d.left() {
			return nil, d.fail("map too long")
		}
		n := int(arg) //nolint:gosec // G115: arg is at most maxItems, checked above
		out := make(map[any]any, n)
		for range n {
			k, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, d.fail("map key must be an integer or text")
			}
			if _, dup := out[k]; dup {
				return nil, d.fail("duplicate map key %v", k)
			}
			v, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case 6:
		return nil, d.fail("tags not supported")
	}
	// major 7: simple values and floats. Floats and the one-byte simple
	// values (info 24 and up) are refused.
	if info >= 24 {
		return nil, d.fail("float or extended simple value not supported")
	}
	switch arg {
	case 20:
		return false, nil
	case 21:
		return true, nil
	case 22:
		return nil, nil
	}
	return nil, d.fail("simple value or float %d not supported", arg)
}

// left is how many input bytes are not read yet.
func (d *decoder) left() uint64 {
	return uint64(len(d.b) - d.off) //nolint:gosec // G115: off never passes len(b)
}
