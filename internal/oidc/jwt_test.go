package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"
)

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func jws(header, payload string, sig []byte) string {
	return enc([]byte(header)) + "." + enc([]byte(payload)) + "." + enc(sig)
}

func TestParseJWT(t *testing.T) {
	for name, raw := range map[string]string{
		"too long":      strings.Repeat("a", MaxTokenLen+1),
		"two parts":     "a.b",
		"header b64":    "!.e30.",
		"header json":   enc([]byte("x")) + ".e30.",
		"payload b64":   enc([]byte(`{}`)) + ".!.",
		"payload json":  enc([]byte(`{}`)) + "." + enc([]byte("x")) + ".",
		"signature b64": enc([]byte(`{}`)) + ".e30.!",
	} {
		if _, err := ParseJWT(raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	tok, err := ParseJWT(jws(`{"alg":"RS256","kid":"k"}`, `{"sub":"x"}`, []byte{1}))
	if err != nil || tok.Header.Kid != "k" || string(tok.Payload) != `{"sub":"x"}` {
		t.Fatal(tok, err)
	}
}

func TestKeySelection(t *testing.T) {
	set := &JWKS{Keys: []JWK{
		{Kty: "RSA", Kid: "a", Use: "enc"},
		{Kty: "RSA", Kid: "b", Alg: "RS512"},
		{Kty: "RSA", Kid: "c"},
		{Kty: "EC", Kid: "d"},
	}}
	tok := func(alg, kid string) *JWT {
		t := &JWT{}
		t.Header.Alg, t.Header.Kid = alg, kid
		return t
	}
	if k, err := set.key(tok("RS256", "c")); err != nil || k.Kid != "c" {
		t.Fatal(k, err)
	}
	for _, c := range []*JWT{tok("RS256", "a"), tok("RS256", "b"), tok("RS256", "z"), tok("none", ""), tok("HS256", "c")} {
		if _, err := set.key(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", c.Header, err)
		}
	}
	// Without a kid, the only key of the type is used; two are ambiguous.
	if k, err := set.key(tok("ES256", "")); err != nil || k.Kid != "d" {
		t.Fatal(k, err)
	}
	set.Keys = append(set.Keys, JWK{Kty: "RSA", Kid: "e"})
	if _, err := set.key(tok("RS256", "")); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestKeyRefusals(t *testing.T) {
	small, err := rsa.GenerateKey(rand.Reader, 1024) //nolint:gosec // G403: the key the verifier must refuse
	if err != nil {
		t.Fatal(err)
	}
	n2048 := enc(new(big.Int).Lsh(big.NewInt(1), 2047).Bytes())
	for name, k := range map[string]JWK{
		"no modulus":    {N: "", E: "AQAB"},
		"bad modulus":   {N: "!", E: "AQAB"},
		"short":         {N: enc(small.N.Bytes()), E: "AQAB"},
		"no exponent":   {N: n2048, E: ""},
		"long exponent": {N: n2048, E: enc([]byte{1, 2, 3, 4, 5})},
		"even exponent": {N: n2048, E: enc([]byte{4})},
		"one":           {N: n2048, E: enc([]byte{1})},
	} {
		if _, err := rsaKey(&k); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, k := range map[string]JWK{
		"curve":     {Crv: "P-384"},
		"bad x":     {Crv: "P-256", X: "!", Y: enc(make([]byte, 32))},
		"short":     {Crv: "P-256", X: enc(make([]byte, 31)), Y: enc(make([]byte, 32))},
		"off curve": {Crv: "P-256", X: enc(make([]byte, 32)), Y: enc(make([]byte, 32))},
	} {
		if _, err := ecKey(&k); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerifySignatures(t *testing.T) {
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pt, _ := ek.PublicKey.Bytes()
	set := &JWKS{Keys: []JWK{
		{Kty: "RSA", Kid: "r", N: enc(rk.N.Bytes()), E: "AQAB"},
		{Kty: "EC", Kid: "e", Crv: "P-256", X: enc(pt[1:33]), Y: enc(pt[33:])},
		{Kty: "RSA", Kid: "badr", N: "!", E: "AQAB"},
		{Kty: "EC", Kid: "bade", Crv: "P-1"},
	}}
	sign := func(alg, kid string, bad bool) *JWT {
		h, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid})
		in := enc(h) + "." + enc([]byte(`{}`))
		d := sha256.Sum256([]byte(in))
		var sig []byte
		if alg == AlgRS256 {
			sig, _ = rsa.SignPKCS1v15(rand.Reader, rk, crypto.SHA256, d[:])
		} else {
			r, s, _ := ecdsa.Sign(rand.Reader, ek, d[:])
			sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
		}
		if bad {
			sig[0] ^= 1
		}
		tok, err := ParseJWT(in + "." + enc(sig))
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	if err := sign(AlgRS256, "r", false).Verify(set); err != nil {
		t.Fatal(err)
	}
	if err := sign(AlgES256, "e", false).Verify(set); err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]*JWT{
		"rsa sig": sign(AlgRS256, "r", true),
		"ec sig":  sign(AlgES256, "e", true),
		"rsa key": sign(AlgRS256, "badr", false),
		"ec key":  sign(AlgES256, "bade", false),
		"no key":  sign(AlgES256, "zz", false),
	} {
		if err := tok.Verify(set); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	short := sign(AlgES256, "e", false)
	short.sig = short.sig[:63]
	if err := short.Verify(set); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestClaimTypes(t *testing.T) {
	var a audience
	if err := json.Unmarshal([]byte(`["x","y"]`), &a); err != nil || len(a) != 2 {
		t.Fatal(a, err)
	}
	if err := json.Unmarshal([]byte(`5`), &a); err == nil {
		t.Fatal("number audience")
	}
	var f flexBool
	for in, want := range map[string]bool{`true`: true, `"true"`: true, `false`: false, `"yes"`: false, `1`: false} {
		if err := json.Unmarshal([]byte(in), &f); err != nil || bool(f) != want {
			t.Errorf("%s: %v %v", in, f, err)
		}
	}
}

// FuzzParseJWT: an ID token from a provider (or an attacker posing as a
// callback) never panics parsing or verification, and verification never
// accepts a token without a valid signature.
func FuzzParseJWT(f *testing.F) {
	f.Add(jws(`{"alg":"RS256","kid":"k"}`, `{"sub":"x"}`, []byte{1, 2}))
	f.Add(jws(`{"alg":"ES256"}`, `{}`, make([]byte, 64)))
	f.Add(jws(`{"alg":"none"}`, `{}`, nil))
	f.Add("a.b.c")
	set := &JWKS{Keys: []JWK{
		{Kty: "RSA", Kid: "k", N: enc(new(big.Int).Lsh(big.NewInt(1), 2047).Bytes()), E: "AQAB"},
		{Kty: "EC", Crv: "P-256", X: enc(make([]byte, 32)), Y: enc(make([]byte, 32))},
	}}
	p := &Provider{Issuer: "https://idp", ClientID: "c"}
	f.Fuzz(func(t *testing.T, raw string) {
		tok, err := ParseJWT(raw)
		if err != nil {
			return
		}
		if tok.Verify(set) == nil {
			t.Fatalf("accepted a forged signature: %q", raw)
		}
		_, _ = p.VerifyIDToken(raw, set, "n", time.Now())
	})
}
