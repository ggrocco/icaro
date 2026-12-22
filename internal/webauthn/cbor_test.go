package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"
)

func mustHex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

func TestDecodeValues(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"00", int64(0)},
		{"17", int64(23)},
		{"1818", int64(24)},
		{"190100", int64(256)},
		{"1a00010000", int64(65536)},
		{"1b0000000100000000", int64(1 << 32)},
		{"20", int64(-1)},
		{"3863", int64(-100)},
		{"43010203", []byte{1, 2, 3}},
		{"6161", "a"},
		{"f4", false},
		{"f5", true},
		{"f6", nil},
	}
	for _, c := range cases {
		got, err := Decode(mustHex(c.in))
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if b, ok := c.want.([]byte); ok {
			if !bytes.Equal(got.([]byte), b) {
				t.Fatalf("%s: %v", c.in, got)
			}
			continue
		}
		if got != c.want {
			t.Fatalf("%s: got %#v want %#v", c.in, got, c.want)
		}
	}
	v, err := Decode(mustHex("a2 01 82 01 02 61 61 a0"))
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[any]any)
	if arr := m[int64(1)].([]any); len(arr) != 2 || arr[1] != int64(2) {
		t.Fatalf("%v", m)
	}
	if len(m["a"].(map[any]any)) != 0 {
		t.Fatalf("%v", m)
	}
}

func TestDecodeRefusals(t *testing.T) {
	cases := map[string]string{
		"empty":           "",
		"trailing":        "0000",
		"truncated arg":   "19 01",
		"reserved info":   "1c",
		"indefinite":      "5f",
		"uint overflow":   "1b 8000000000000000",
		"nint overflow":   "3b 8000000000000000",
		"string too long": "45 0102",
		"array too long":  "9a 00010000",
		"array short":     "82 01",
		"map too long":    "ba 00010000",
		"map bad key":     "a1 40 01",
		"map dup key":     "a2 01 01 01 02",
		"map key error":   "a1 ff",
		"map value error": "a1 01",
		"tag":             "c0 00",
		"float16":         "f9 0000",
		"float32":         "fa 00000000",
		"simple 24":       "f8 14",
		"undefined":       "f7",
	}
	for name, in := range cases {
		if _, err := Decode(mustHex(in)); !errors.Is(err, errCBOR) {
			t.Fatalf("%s: want errCBOR, got %v", name, err)
		}
	}
	deep := strings.Repeat("81", maxDepth+2) + "00"
	if _, err := Decode(mustHex(deep)); err == nil || !strings.Contains(err.Error(), "deeply") {
		t.Fatalf("deep: %v", err)
	}
}

func TestDecodePrefix(t *testing.T) {
	v, n, err := DecodePrefix(mustHex("01 02"))
	if err != nil || v != int64(1) || n != 1 {
		t.Fatalf("%v %d %v", v, n, err)
	}
	if _, _, err := DecodePrefix(nil); err == nil {
		t.Fatal("empty accepted")
	}
}

// coseMap builds a COSE key's CBOR by hand.
func coseMap(pairs ...[2][]byte) []byte {
	b := []byte{0xa0 | byte(len(pairs))} //nolint:gosec // G115: a test's few pairs
	for _, p := range pairs {
		b = append(append(b, p[0]...), p[1]...)
	}
	return b
}

func cbytes(b []byte) []byte {
	if len(b) < 24 {
		return append([]byte{0x40 | byte(len(b))}, b...) //nolint:gosec // G115: under 24
	}
	if len(b) < 256 {
		return append([]byte{0x58, byte(len(b))}, b...) //nolint:gosec // G115: under 256
	}
	return append([]byte{0x59, byte(len(b) >> 8), byte(len(b))}, b...) //nolint:gosec // G115: under 65536
}

var (
	kKty = []byte{0x01}
	kAlg = []byte{0x03}
	kCrv = []byte{0x20}
	kX   = []byte{0x21}
	kY   = []byte{0x22}
	v1   = []byte{0x01}
	v2   = []byte{0x02}
	v3   = []byte{0x03}
	v6   = []byte{0x06}
	es   = []byte{0x26}             // -7
	ed   = []byte{0x27}             // -8
	rs   = []byte{0x39, 0x01, 0x00} // -257
)

func TestParsePublicKeyRefusals(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pt, _ := k.PublicKey.Bytes()
	x, y := pt[1:33], pt[33:]
	big2048, _ := rsa.GenerateKey(rand.Reader, 2048)
	small := new(big.Int).Lsh(big.NewInt(1), 1023).Bytes()
	cases := map[string][]byte{
		"not cbor":     {0xff},
		"not map":      {0x01},
		"no alg":       coseMap([2][]byte{kKty, v2}),
		"ec curve":     coseMap([2][]byte{kKty, v2}, [2][]byte{kAlg, es}, [2][]byte{kCrv, v2}, [2][]byte{kX, cbytes(x)}, [2][]byte{kY, cbytes(y)}),
		"ec short x":   coseMap([2][]byte{kKty, v2}, [2][]byte{kAlg, es}, [2][]byte{kCrv, v1}, [2][]byte{kX, cbytes(x[:31])}, [2][]byte{kY, cbytes(y)}),
		"ec off curve": coseMap([2][]byte{kKty, v2}, [2][]byte{kAlg, es}, [2][]byte{kCrv, v1}, [2][]byte{kX, cbytes(make([]byte, 32))}, [2][]byte{kY, cbytes(y)}),
		"ed curve":     coseMap([2][]byte{kKty, v1}, [2][]byte{kAlg, ed}, [2][]byte{kCrv, v1}, [2][]byte{kX, cbytes(x)}),
		"ed short":     coseMap([2][]byte{kKty, v1}, [2][]byte{kAlg, ed}, [2][]byte{kCrv, v6}, [2][]byte{kX, cbytes(x[:5])}),
		"rsa small":    coseMap([2][]byte{kKty, v3}, [2][]byte{kAlg, rs}, [2][]byte{kCrv, cbytes(small)}, [2][]byte{kX, cbytes([]byte{1, 0, 1})}),
		"rsa even e":   coseMap([2][]byte{kKty, v3}, [2][]byte{kAlg, rs}, [2][]byte{kCrv, cbytes(big2048.N.Bytes())}, [2][]byte{kX, cbytes([]byte{4})}),
		"rsa no e":     coseMap([2][]byte{kKty, v3}, [2][]byte{kAlg, rs}, [2][]byte{kCrv, cbytes(big2048.N.Bytes())}),
		"rsa long e":   coseMap([2][]byte{kKty, v3}, [2][]byte{kAlg, rs}, [2][]byte{kCrv, cbytes(big2048.N.Bytes())}, [2][]byte{kX, cbytes([]byte{1, 0, 0, 0, 1})}),
		"mismatch":     coseMap([2][]byte{kKty, v2}, [2][]byte{kAlg, ed}),
	}
	for name, in := range cases {
		if _, err := ParsePublicKey(in); !errors.Is(err, errKey) {
			t.Fatalf("%s: want errKey, got %v", name, err)
		}
	}
	good := coseMap([2][]byte{kKty, v3}, [2][]byte{kAlg, rs}, [2][]byte{kCrv, cbytes(big2048.N.Bytes())}, [2][]byte{kX, cbytes([]byte{1, 0, 1})})
	if _, err := ParsePublicKey(good); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyWithWrongKeyType(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, alg := range []int64{AlgES256, AlgEdDSA, AlgRS256, 1} {
		if err := verifyWith(alg, "not a key", []byte("m"), []byte("s")); !errors.Is(err, errSignature) {
			t.Fatalf("alg %d: %v", alg, err)
		}
	}
	if err := verifyWith(AlgES256, &k.PublicKey, []byte("m"), []byte("s")); !errors.Is(err, errSignature) {
		t.Fatal(err)
	}
}

func TestParseAuthData(t *testing.T) {
	base := make([]byte, 37)
	base[32] = FlagUP | FlagUV
	a, err := ParseAuthData(base)
	if err != nil || !a.Has(FlagUP|FlagUV) || a.Has(FlagAT) {
		t.Fatalf("%+v %v", a, err)
	}
	ext := append(append([]byte(nil), base...), 0xa0)
	ext[32] |= FlagED
	if _, err := ParseAuthData(ext); err != nil {
		t.Fatal(err)
	}
	at := func(n int, tail []byte) []byte {
		b := append([]byte(nil), base...)
		b[32] |= FlagAT
		b = append(b, make([]byte, 16)...)
		b = append(b, byte(n>>8), byte(n)) //nolint:gosec // G115: a test length
		b = append(b, make([]byte, n)...)
		return append(b, tail...)
	}
	cases := map[string][]byte{
		"short":          base[:36],
		"trailing":       append(append([]byte(nil), base...), 0),
		"at truncated":   func() []byte { b := append([]byte(nil), base...); b[32] |= FlagAT; return append(b, 1, 2) }(),
		"at zero id":     at(0, []byte{0xa0}),
		"at id too long": at(1024, []byte{0xa0}),
		"at id past end": func() []byte { b := at(4, nil); return b[:len(b)-2] }(),
		"at bad key":     at(4, []byte{0xff}),
		"ext not map":    func() []byte { b := append(append([]byte(nil), base...), 0x01); b[32] |= FlagED; return b }(),
		"ext bad cbor":   func() []byte { b := append(append([]byte(nil), base...), 0xff); b[32] |= FlagED; return b }(),
	}
	for name, in := range cases {
		if _, err := ParseAuthData(in); !errors.Is(err, errAuthData) {
			t.Fatalf("%s: want errAuthData, got %v", name, err)
		}
	}
	ok, err := ParseAuthData(at(4, []byte{0xa0}))
	if err != nil || len(ok.CredentialID) != 4 || len(ok.AAGUID) != 16 || !bytes.Equal(ok.PublicKey, []byte{0xa0}) {
		t.Fatalf("%+v %v", ok, err)
	}
}
