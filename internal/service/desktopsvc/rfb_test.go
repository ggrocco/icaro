package desktopsvc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

// lease is a Control whose answer a test sets.
type lease struct {
	holds  bool
	asked  int
	inputs int
}

func (l *lease) Controls() bool { l.asked++; return l.holds }
func (l *lease) Input()         { l.inputs++ }

// rfb builds client byte streams.
type rfb struct{ bytes.Buffer }

func (b *rfb) hello(version string, security ...byte) *rfb {
	_, _ = b.WriteString(version)
	_, _ = b.Write(security)
	_ = b.WriteByte(0) // ClientInit: not shared
	return b
}

func (b *rfb) pixelFormat() *rfb {
	_ = b.WriteByte(msgSetPixelFormat)
	_, _ = b.Write(bytes.Repeat([]byte{7}, 19))
	return b
}

func (b *rfb) encodings(es ...int32) *rfb {
	_, _ = b.Write([]byte{msgSetEncodings, 0})
	_ = binary.Write(b, binary.BigEndian, uint16(len(es))) //nolint:gosec // G115: a test's few encodings
	for _, e := range es {
		_ = binary.Write(b, binary.BigEndian, e)
	}
	return b
}

func (b *rfb) update() *rfb {
	_, _ = b.Write([]byte{msgFramebufferUpdate, 1, 0, 0, 0, 0, 4, 0, 3, 0})
	return b
}

func (b *rfb) key() *rfb {
	_, _ = b.Write([]byte{msgKeyEvent, 1, 0, 0, 0, 0, 0, 'a'})
	return b
}

func (b *rfb) pointer() *rfb {
	_, _ = b.Write([]byte{msgPointerEvent, 1, 0, 10, 0, 20})
	return b
}

func filtered(t *testing.T, in []byte, c Control) ([]byte, error) {
	t.Helper()
	var out bytes.Buffer
	err := FilterRFB(&out, bytes.NewReader(in), c)
	return out.Bytes(), err
}

func TestFilterRFB(t *testing.T) {
	stream := func() *rfb {
		return new(rfb).hello("RFB 003.008\n", securityNone).pixelFormat().
			encodings(7, -308, 0, -316, -223, int32(-0x3f5e1a32), -258, -312, -313, -309, 16, -30, -250, 0x574d5664).
			update().key().pointer().update()
	}
	// What x11vnc must see: shared, the drawing encodings only, and no input.
	want := new(rfb)
	_, _ = want.WriteString("RFB 003.008\n")
	_, _ = want.Write([]byte{securityNone, 1})
	want.pixelFormat().encodings(7, 0, -223, 16, -30, -250, 0x574d5664).update().update()

	l := &lease{}
	got, err := filtered(t, stream().Bytes(), l)
	if err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("view-only: %v\n got %x\nwant %x", err, got, want.Bytes())
	}
	if l.asked != 2 || l.inputs != 0 {
		t.Fatalf("view-only lease: %+v", l)
	}

	// With the lease, key and pointer events pass and postpone expiry.
	held := new(rfb)
	_, _ = held.WriteString("RFB 003.008\n")
	_, _ = held.Write([]byte{securityNone, 1})
	held.pixelFormat().encodings(7, 0, -223, 16, -30, -250, 0x574d5664).update().key().pointer().update()
	l = &lease{holds: true}
	if got, err := filtered(t, stream().Bytes(), l); err != nil || !bytes.Equal(got, held.Bytes()) || l.inputs != 2 {
		t.Fatalf("held: %v %+v\n got %x\nwant %x", err, l, got, held.Bytes())
	}

	// The lease is read for each event: taken and lost mid-stream.
	sw := &switching{}
	in := new(rfb).hello("RFB 003.007\n", securityNone).key().key().pointer().pointer()
	got, err = filtered(t, in.Bytes(), sw)
	exp := append([]byte("RFB 003.007\n"), securityNone, 1)
	exp = append(exp, new(rfb).key().pointer().Bytes()...)
	if err != nil || !bytes.Equal(got, exp) {
		t.Fatalf("switching: %v %x", err, got)
	}

	// 3.3 lets the server choose security: the client sends none.
	got, err = filtered(t, new(rfb).hello("RFB 003.003\n").update().Bytes(), &lease{})
	if err != nil || !bytes.Equal(got, append(append([]byte("RFB 003.003\n"), 1), new(rfb).update().Bytes()...)) {
		t.Fatalf("3.3: %v %x", err, got)
	}

	// Nothing sent is no error.
	if got, err := filtered(t, nil, &lease{}); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %x", err, got)
	}
}

// switching holds the lease for every other question.
type switching struct{ n int }

func (s *switching) Controls() bool { s.n++; return s.n%2 == 1 }
func (s *switching) Input()         {}

func TestFilterRFBRefusals(t *testing.T) {
	ok := func() *rfb { return new(rfb).hello("RFB 003.008\n", securityNone).update() }
	for name, c := range map[string]struct {
		in   []byte
		want error
		out  int // bytes that still pass before the refusal
	}{
		"version":   {[]byte("RFB 004.000\n"), ErrRefused, 0},
		"garbage":   {[]byte("GET / HTTP/1.1\r\n"), ErrRefused, 0},
		"vnc auth":  {[]byte("RFB 003.008\n\x02"), ErrRefused, 12},
		"tight":     {[]byte("RFB 003.007\n\x10"), ErrRefused, 12},
		"clipboard": {append(ok().Bytes(), msgClientCutText, 0, 0, 0, 0, 0, 0, 1, 'x'), ErrRefused, 24},
		"file":      {append(ok().Bytes(), 7, 0, 0, 0), ErrRefused, 24},
		"qemu":      {append(ok().Bytes(), 255, 0, 0, 1), ErrRefused, 24},
		"desktop":   {append(ok().Bytes(), 251, 0), ErrRefused, 24},
		"cut":       {append(ok().Bytes(), msgPointerEvent, 1, 0), io.ErrUnexpectedEOF, 24},
		"cut list":  {append(ok().Bytes(), msgSetEncodings, 0, 0, 2, 0, 0, 0, 0), io.ErrUnexpectedEOF, 24},
		"cut head":  {append(ok().Bytes(), msgSetEncodings, 0), io.ErrUnexpectedEOF, 24},
		"cut fixed": {append(ok().Bytes(), msgSetPixelFormat, 1, 2), io.ErrUnexpectedEOF, 24},
		"cut hello": {[]byte("RFB 003"), io.ErrUnexpectedEOF, 0},
	} {
		got, err := filtered(t, c.in, &lease{holds: true})
		if !errors.Is(err, c.want) || len(got) != c.out {
			t.Errorf("%s: %v, %d bytes passed (%x)", name, err, len(got), got)
		}
	}
}

// brokenPipe fails every write.
type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestFilterRFBWriteError(t *testing.T) {
	for _, in := range [][]byte{
		[]byte("RFB 003.008\n\x01\x00"),
		[]byte("RFB 003.003\n\x00"),
		new(rfb).hello("RFB 003.008\n", securityNone).update().Bytes(),
	} {
		if err := FilterRFB(brokenPipe{}, bytes.NewReader(in), &lease{}); !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("%q: %v", in, err)
		}
	}
	// A big SetEncodings goes out whole, past the writer's buffer.
	es := make([]int32, 2000)
	in := new(rfb).hello("RFB 003.008\n", securityNone).encodings(es...).Bytes()
	if err := FilterRFB(&limited{n: 100}, bytes.NewReader(in), &lease{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	// A refusal still flushes what passed before it.
	var out bytes.Buffer
	if err := FilterRFB(&out, bytes.NewReader(append(new(rfb).hello("RFB 003.008\n", securityNone).update().Bytes(), 99)), &lease{}); !errors.Is(err, ErrRefused) || out.Len() != 24 {
		t.Fatal(err, out.Len())
	}
}

// limited takes n bytes, then fails.
type limited struct{ n int }

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.n {
		k := l.n
		l.n = 0
		return k, io.ErrShortWrite
	}
	l.n -= len(p)
	return len(p), nil
}

func TestFilterRFBReadError(t *testing.T) {
	boom := errors.New("socket reset")
	r := io.MultiReader(bytes.NewReader(new(rfb).hello("RFB 003.008\n", securityNone).Bytes()), failing{boom})
	var out bytes.Buffer
	if err := FilterRFB(&out, r, &lease{}); !errors.Is(err, boom) || out.Len() != 14 {
		t.Fatal(err, out.Len())
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// recorder is a Control that holds the lease and counts the key and
// pointer events it is asked about.
type recorder struct{ events int }

func (r *recorder) Controls() bool { r.events++; return true }
func (r *recorder) Input()         {}

// FuzzRFBClient feeds the filter arbitrary client streams. Whatever comes
// in, what goes out is a stream the filter passes unchanged: a valid
// handshake asking for a shared session, then only messages it knows, with
// drawing encodings only, and no key or pointer event without the lease.
func FuzzRFBClient(f *testing.F) {
	f.Add(new(rfb).hello("RFB 003.008\n", securityNone).pixelFormat().encodings(7, -308, 0).update().key().pointer().Bytes(), false)
	f.Add(new(rfb).hello("RFB 003.003\n").key().pointer().Bytes(), true)
	f.Add(new(rfb).hello("RFB 003.007\n", 2).Bytes(), true)
	f.Add(append(new(rfb).hello("RFB 003.008\n", securityNone).Bytes(), msgClientCutText, 0, 0, 0, 0, 0, 0, 0), true)
	f.Add([]byte("RFB 003.008\n\x01\x00\x02\x00\xff\xff"), false)
	f.Fuzz(func(t *testing.T, in []byte, holds bool) {
		var once bytes.Buffer
		_ = FilterRFB(&once, bytes.NewReader(in), &lease{holds: holds})
		rec := &recorder{}
		var twice bytes.Buffer
		if err := FilterRFB(&twice, bytes.NewReader(once.Bytes()), rec); err != nil {
			t.Fatalf("the filter's own output is refused: %v\n in %x\nout %x", err, in, once.Bytes())
		}
		if !bytes.Equal(once.Bytes(), twice.Bytes()) {
			t.Fatalf("the filter changes its own output\nonce  %x\ntwice %x", once.Bytes(), twice.Bytes())
		}
		if !holds && rec.events > 0 {
			t.Fatalf("%d key or pointer events passed without the lease: %x", rec.events, once.Bytes())
		}
		out := once.Bytes()
		if len(out) > 0 && len(out) < 12 {
			t.Fatalf("a partial version passed: %x", out)
		}
		init := 13 // after the version and the security type
		if bytes.HasPrefix(out, []byte("RFB 003.003\n")) {
			init = 12
		}
		if len(out) > init && out[init] != 1 {
			t.Fatalf("ClientInit did not ask for a shared session: %x", out)
		}
	})
}
