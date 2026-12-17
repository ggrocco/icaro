package cdp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestFrames(t *testing.T) {
	var buf bytes.Buffer
	for _, p := range [][]byte{[]byte(`{"id":1}`), {}, bytes.Repeat([]byte("x"), 70000)} {
		if err := WriteFrame(&buf, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int{8, 0, 70000} {
		p, err := ReadFrame(&buf)
		if err != nil || len(p) != want {
			t.Fatalf("got %d bytes, %v; want %d", len(p), err, want)
		}
	}
	if _, err := ReadFrame(&buf); !errors.Is(err, io.EOF) {
		t.Fatalf("a clean end: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{0, 0})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a cut header: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{0, 0, 0, 5, 'a'})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a cut body: %v", err)
	}
	var big [4]byte
	binary.BigEndian.PutUint32(big[:], MaxFrame+1)
	if _, err := ReadFrame(bytes.NewReader(big[:])); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("an oversized length is refused before reading: %v", err)
	}
	if err := WriteFrame(io.Discard, make([]byte, MaxFrame+1)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("writing an oversized frame: %v", err)
	}
}

func TestDecode(t *testing.T) {
	for _, ok := range []string{
		`{"id":1,"result":{}}`,
		`{"id":7,"result":{"targetId":"AB12"},"sessionId":"S-1_x"}`,
		`{"id":2,"error":{"code":-32000,"message":"No node"}}`,
		`{"method":"Page.loadEventFired","params":{"timestamp":1}}`,
		`{"method":"Target.targetCreated"}`,
		`{"method":"Icaro.browserExited","params":null}`,
		`{"id":3,"result":{},"unknown":1}`,
	} {
		if _, err := Decode([]byte(ok)); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		``, `[]`, `{"id":1}`, `{"id":1,"result":{},"error":{"code":1,"message":"x"}}`, `{"id":-1,"result":{}}`,
		`{"id":1,"method":"Page.enable","result":{}}`, `{"id":1,"params":{},"result":{}}`, `{"id":1,"result":[]}`,
		`{"id":1,"result":null}`, `{"id":1.5,"result":{}}`, `{"method":"Page.x","params":"s"}`, `{"method":"Page.x","result":{}}`,
		`{"method":"nodot"}`, `{"method":".x"}`, `{"method":"x."}`, `{"method":"a.b.c"}`, `{"method":"Page.x y"}`,
		`{"method":"` + strings.Repeat("a", 64) + "." + strings.Repeat("b", 64) + `"}`, `{"method":"Page.x","sessionId":"a/b"}`,
		`{"method":"Page.x","sessionId":"` + strings.Repeat("s", 129) + `"}`, `{"id":1,"error":{"code":1,"message":"` + strings.Repeat("e", 4097) + `"}}`,
		`{"method":"Page.x"} {}`, `{}`, `{"id":0,"result":{}}`,
	} {
		if m, err := Decode([]byte(bad)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%.80s: got %+v, %v", bad, m, err)
		}
	}
	m, _ := Decode([]byte(`{"id":2,"error":{"code":-32000,"message":"No node"}}`))
	if !m.IsResponse() || m.Error.Error() != "cdp: No node (-32000)" {
		t.Fatalf("%+v", m)
	}
}
