package webauthntest

import (
	"bytes"
	"crypto/rand"
	"testing"

	"icaro/internal/webauthn"
)

func TestEncodeDecodes(t *testing.T) {
	v := map[any]any{
		"a":          []any{1, int64(-300), true, false, nil, "s", []byte{1}},
		int64(70000): int64(1 << 33), int64(-2): int64(256),
	}
	got, err := webauthn.Decode(Encode(v))
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[any]any)
	if m[int64(70000)] != int64(1<<33) || m[int64(-2)] != int64(256) {
		t.Fatalf("%v", m)
	}
	arr := m["a"].([]any)
	if arr[0] != int64(1) || arr[1] != int64(-300) || arr[2] != true || arr[4] != nil || !bytes.Equal(arr[6].([]byte), []byte{1}) {
		t.Fatalf("%v", arr)
	}
	for _, bad := range []any{1.5} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			Encode(bad)
		}()
	}
}

func TestCeremonies(t *testing.T) {
	rp := webauthn.RP{ID: "example.com", Origins: []string{"https://example.com"}}
	for _, alg := range webauthn.Algorithms {
		for _, format := range []string{"none", "packed"} {
			a := New("example.com", "https://example.com", alg)
			a.Format = format
			ch := make([]byte, 32)
			_, _ = rand.Read(ch)
			c, err := rp.VerifyRegistration(ch, a.Create(rp.CreationOptions(webauthn.User{ID: []byte("h")}, ch, nil)))
			if err != nil {
				t.Fatal(err)
			}
			r := a.Get(rp.RequestOptions(ch))
			r.Response.ClientDataJSON = ClientData("webauthn.get", ch, "https://example.com")
			a.Resign(r)
			if _, err := rp.VerifyAssertion(ch, c, []byte("h"), r); err != nil {
				t.Fatalf("alg %d: %v", alg, err)
			}
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()
		New("x", "y", webauthn.AlgES256).Get(webauthn.RequestOptions{})
	}()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()
		COSEKey("bad", 0)
	}()
}
