package webauthn_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"icaro/internal/webauthn"
	wt "icaro/internal/webauthn/webauthntest"
)

const origin = "http://localhost:8787"

var rp = webauthn.RP{ID: "localhost", Name: "Ícaro", Origins: []string{origin}}

func challenge() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}

var user = webauthn.User{ID: []byte("handle-0123456789abcdef-0123456"), Name: "alice", DisplayName: "Alice"}

func register(t *testing.T, a *wt.Authenticator) (*webauthn.Credential, []byte) {
	t.Helper()
	ch := challenge()
	o := rp.CreationOptions(user, ch, nil)
	c, err := rp.VerifyRegistration(ch, a.Create(o))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return c, ch
}

func TestRoundTripEveryAlgorithm(t *testing.T) {
	for _, alg := range webauthn.Algorithms {
		for _, format := range []string{"none", "packed"} {
			a := wt.New("localhost", origin, alg)
			a.Format = format
			c, _ := register(t, a)
			if c.Alg != alg || len(c.ID) != 32 || c.SignCount != 1 {
				t.Fatalf("alg %d: credential %+v", alg, c)
			}
			if !slicesEq(c.Transports, []string{"internal", "hybrid"}) {
				t.Fatalf("transports %v", c.Transports)
			}
			ch := challenge()
			res, err := rp.VerifyAssertion(ch, c, user.ID, a.Get(rp.RequestOptions(ch)))
			if err != nil {
				t.Fatalf("alg %d %s: assertion: %v", alg, format, err)
			}
			if res.SignCount != 2 {
				t.Fatalf("sign count %d", res.SignCount)
			}
		}
	}
}

func slicesEq(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestOptions(t *testing.T) {
	ch := challenge()
	o := rp.CreationOptions(user, ch, nil)
	b, _ := json.Marshal(o)
	for _, want := range []string{`"residentKey":"required"`, `"userVerification":"required"`, `"attestation":"none"`, `"excludeCredentials":[]`, `"alg":-7`, `"alg":-8`, `"alg":-257`, `"id":"localhost"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("creation options miss %s: %s", want, b)
		}
	}
	ro := rp.RequestOptions(ch)
	b, _ = json.Marshal(ro)
	if !strings.Contains(string(b), `"allowCredentials":[]`) || !strings.Contains(string(b), `"rpId":"localhost"`) {
		t.Fatalf("request options %s", b)
	}
	excl := rp.CreationOptions(user, ch, []webauthn.CredentialDesc{{Type: "public-key", ID: []byte{1}}})
	if len(excl.ExcludeCredentials) != 1 {
		t.Fatal("exclude lost")
	}
}

func TestB64(t *testing.T) {
	var b webauthn.B64
	if err := json.Unmarshal([]byte(`"AQI="`), &b); err != nil || !bytes.Equal(b, []byte{1, 2}) {
		t.Fatalf("padded: %v %v", b, err)
	}
	if err := json.Unmarshal([]byte(`"!!"`), &b); err == nil {
		t.Fatal("bad base64 accepted")
	}
	if err := json.Unmarshal([]byte(`3`), &b); err == nil {
		t.Fatal("number accepted")
	}
	out, _ := json.Marshal(webauthn.B64{0xfb, 0xff})
	if string(out) != `"-_8"` {
		t.Fatalf("marshal %s", out)
	}
}

func TestRegistrationRefusals(t *testing.T) {
	cases := map[string]func(a *wt.Authenticator, r *webauthn.RegistrationResponse, ch []byte){
		"type": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) { r.Type = "x" },
		"id mismatch": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) {
			r.ID = "AAAA"
		},
		"empty raw id": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) { r.RawID, r.ID = nil, "" },
		"client type": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, ch []byte) {
			r.Response.ClientDataJSON = wt.ClientData("webauthn.get", ch, origin)
		},
		"challenge": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) {
			r.Response.ClientDataJSON = wt.ClientData("webauthn.create", challenge(), origin)
		},
		"origin": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, ch []byte) {
			r.Response.ClientDataJSON = wt.ClientData("webauthn.create", ch, "http://evil.localhost:8787")
		},
		"cross origin": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, ch []byte) {
			r.Response.ClientDataJSON, _ = json.Marshal(map[string]any{"type": "webauthn.create", "challenge": base64.RawURLEncoding.EncodeToString(ch), "origin": origin, "crossOrigin": true})
		},
		"client json": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) {
			r.Response.ClientDataJSON = []byte("{")
		},
		"attestation cbor": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) {
			r.Response.AttestationObject = []byte{0xff}
		},
		"attestation array": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) {
			r.Response.AttestationObject = wt.Encode([]any{})
		},
		"attestation fields": func(_ *wt.Authenticator, r *webauthn.RegistrationResponse, _ []byte) {
			r.Response.AttestationObject = wt.Encode(map[any]any{"fmt": "none"})
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			a := wt.New("localhost", origin, webauthn.AlgES256)
			ch := challenge()
			r := a.Create(rp.CreationOptions(user, ch, nil))
			mut(a, r, ch)
			if _, err := rp.VerifyRegistration(ch, r); !errors.Is(err, webauthn.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

// reattest rebuilds the attestation object of r with a new fmt, statement
// or authenticator data.
func reattest(t *testing.T, r *webauthn.RegistrationResponse, edit func(obj map[any]any)) {
	t.Helper()
	v, err := webauthn.Decode(r.Response.AttestationObject)
	if err != nil {
		t.Fatal(err)
	}
	obj := v.(map[any]any)
	edit(obj)
	r.Response.AttestationObject = wt.Encode(obj)
}

func TestRegistrationAuthDataRefusals(t *testing.T) {
	cases := map[string]func(auth []byte) []byte{
		"rp hash":   func(b []byte) []byte { b[0] ^= 1; return b },
		"no UP":     func(b []byte) []byte { b[32] &^= webauthn.FlagUP; return b },
		"no UV":     func(b []byte) []byte { b[32] &^= webauthn.FlagUV; return b },
		"BS w/o BE": func(b []byte) []byte { b[32] |= webauthn.FlagBS; return b },
		"no AT": func(b []byte) []byte {
			return append(append([]byte(nil), b[:32]...), b[32]&^webauthn.FlagAT, 0, 0, 0, 1)
		},
		"cred id": func(b []byte) []byte { b[55] ^= 1; return b },
		"bad key": func(b []byte) []byte {
			n := int(binary.BigEndian.Uint16(b[53:55]))
			return append(b[:55+n], wt.Encode(map[any]any{int64(1): int64(9), int64(3): int64(-7)})...)
		},
		"truncated": func(b []byte) []byte { return b[:20] },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			a := wt.New("localhost", origin, webauthn.AlgES256)
			ch := challenge()
			r := a.Create(rp.CreationOptions(user, ch, nil))
			reattest(t, r, func(obj map[any]any) { obj["authData"] = mut(obj["authData"].([]byte)) })
			if _, err := rp.VerifyRegistration(ch, r); !errors.Is(err, webauthn.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestAttestationFormats(t *testing.T) {
	newReg := func(format string) (*wt.Authenticator, *webauthn.RegistrationResponse, []byte) {
		a := wt.New("localhost", origin, webauthn.AlgES256)
		a.Format = format
		ch := challenge()
		return a, a.Create(rp.CreationOptions(user, ch, nil)), ch
	}
	refuse := func(t *testing.T, r *webauthn.RegistrationResponse, ch []byte, want string) {
		t.Helper()
		_, err := rp.VerifyRegistration(ch, r)
		if !errors.Is(err, webauthn.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	t.Run("unknown format", func(t *testing.T) {
		_, r, ch := newReg("none")
		reattest(t, r, func(o map[any]any) { o["fmt"] = "tpm" })
		refuse(t, r, ch, "not accepted")
	})
	t.Run("none with statement", func(t *testing.T) {
		_, r, ch := newReg("none")
		reattest(t, r, func(o map[any]any) { o["attStmt"] = map[any]any{"x": int64(1)} })
		refuse(t, r, ch, "empty statement")
	})
	t.Run("packed missing sig", func(t *testing.T) {
		_, r, ch := newReg("packed")
		reattest(t, r, func(o map[any]any) { delete(o["attStmt"].(map[any]any), "sig") })
		refuse(t, r, ch, "needs alg and sig")
	})
	t.Run("packed alg mismatch", func(t *testing.T) {
		_, r, ch := newReg("packed")
		reattest(t, r, func(o map[any]any) { o["attStmt"].(map[any]any)["alg"] = int64(webauthn.AlgEdDSA) })
		refuse(t, r, ch, "differs")
	})
	t.Run("packed bad sig", func(t *testing.T) {
		_, r, ch := newReg("packed")
		reattest(t, r, func(o map[any]any) { o["attStmt"].(map[any]any)["sig"] = []byte{1, 2, 3} })
		refuse(t, r, ch, "self attestation")
	})
	// x5c: sign the attestation with a certificate key.
	certKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "att"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &certKey.PublicKey, certKey)
	if err != nil {
		t.Fatal(err)
	}
	x5c := func(t *testing.T, r *webauthn.RegistrationResponse, chain any, signer *ecdsa.PrivateKey) {
		reattest(t, r, func(o map[any]any) {
			sum := sha256.Sum256(r.Response.ClientDataJSON)
			msg := append(append([]byte(nil), o["authData"].([]byte)...), sum[:]...)
			h := sha256.Sum256(msg)
			sig, _ := ecdsa.SignASN1(rand.Reader, signer, h[:])
			o["attStmt"] = map[any]any{"alg": int64(webauthn.AlgES256), "sig": sig, "x5c": chain}
		})
	}
	t.Run("packed x5c", func(t *testing.T) {
		_, r, ch := newReg("packed")
		x5c(t, r, []any{der}, certKey)
		if _, err := rp.VerifyRegistration(ch, r); err != nil {
			t.Fatal(err)
		}
	})
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for name, tc := range map[string]struct {
		chain  any
		signer *ecdsa.PrivateKey
		want   string
	}{
		"x5c wrong key":  {[]any{der}, other, "packed attestation"},
		"x5c empty":      {[]any{}, certKey, "non-empty"},
		"x5c not array":  {int64(1), certKey, "non-empty"},
		"x5c not bytes":  {[]any{"x"}, certKey, "must be bytes"},
		"x5c not a cert": {[]any{[]byte{1}}, certKey, "certificate"},
	} {
		t.Run(name, func(t *testing.T) {
			_, r, ch := newReg("packed")
			x5c(t, r, tc.chain, tc.signer)
			refuse(t, r, ch, tc.want)
		})
	}
}

func TestAssertionRefusals(t *testing.T) {
	type mut func(a *wt.Authenticator, r *webauthn.AssertionResponse, ch []byte, c *webauthn.Credential)
	resignFlags := func(f func(b byte) byte) mut {
		return func(a *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Response.AuthenticatorData[32] = f(r.Response.AuthenticatorData[32])
			a.Resign(r)
		}
	}
	cases := map[string]mut{
		"type": func(_ *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Type = "x"
		},
		"other cred": func(_ *wt.Authenticator, _ *webauthn.AssertionResponse, _ []byte, c *webauthn.Credential) {
			c.ID = []byte{9}
		},
		"user handle": func(_ *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Response.UserHandle = []byte("someone-else")
		},
		"client type": func(a *wt.Authenticator, r *webauthn.AssertionResponse, ch []byte, _ *webauthn.Credential) {
			r.Response.ClientDataJSON = wt.ClientData("webauthn.create", ch, origin)
			a.Resign(r)
		},
		"challenge": func(a *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Response.ClientDataJSON = wt.ClientData("webauthn.get", challenge(), origin)
			a.Resign(r)
		},
		"auth data": func(_ *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Response.AuthenticatorData = []byte{1}
		},
		"rp hash": func(a *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Response.AuthenticatorData[0] ^= 1
			a.Resign(r)
		},
		"no UV":  resignFlags(func(b byte) byte { return b &^ webauthn.FlagUV }),
		"AT set": resignFlags(func(b byte) byte { return b | webauthn.FlagAT }),
		"signature": func(_ *wt.Authenticator, r *webauthn.AssertionResponse, _ []byte, _ *webauthn.Credential) {
			r.Response.Signature[len(r.Response.Signature)-1] ^= 1
		},
		"stored key": func(_ *wt.Authenticator, _ *webauthn.AssertionResponse, _ []byte, c *webauthn.Credential) {
			c.PublicKey = []byte{0xa0}
		},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			a := wt.New("localhost", origin, webauthn.AlgES256)
			c, _ := register(t, a)
			ch := challenge()
			r := a.Get(rp.RequestOptions(ch))
			m(a, r, ch, c)
			if _, err := rp.VerifyAssertion(ch, c, user.ID, r); !errors.Is(err, webauthn.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestAssertionWithoutUserHandle(t *testing.T) {
	a := wt.New("localhost", origin, webauthn.AlgEdDSA)
	c, _ := register(t, a)
	ch := challenge()
	r := a.Get(rp.RequestOptions(ch))
	r.Response.UserHandle = nil
	if _, err := rp.VerifyAssertion(ch, c, user.ID, r); err != nil {
		t.Fatal(err)
	}
}

func TestSignCounter(t *testing.T) {
	a := wt.New("localhost", origin, webauthn.AlgES256)
	c, _ := register(t, a)
	c.SignCount = 10 // a counter at or below the stored one is a clone
	ch := challenge()
	if _, err := rp.VerifyAssertion(ch, c, user.ID, a.Get(rp.RequestOptions(ch))); !errors.Is(err, webauthn.ErrCloned) {
		t.Fatalf("want ErrCloned, got %v", err)
	}
	// A synced passkey always reports zero: allowed while stored is zero.
	s := wt.New("localhost", origin, webauthn.AlgES256)
	s.Counter, s.Step = 0, 0
	s.Flags |= webauthn.FlagBE | webauthn.FlagBS
	sc, _ := register(t, s)
	if !sc.BackupEligible || !sc.BackupState {
		t.Fatalf("backup flags %+v", sc)
	}
	for range 2 {
		ch := challenge()
		res, err := rp.VerifyAssertion(ch, sc, user.ID, s.Get(rp.RequestOptions(ch)))
		if err != nil || res.SignCount != 0 || !res.BackupState {
			t.Fatalf("synced: %+v %v", res, err)
		}
	}
}

func TestCleanTransports(t *testing.T) {
	a := wt.New("localhost", origin, webauthn.AlgES256)
	ch := challenge()
	r := a.Create(rp.CreationOptions(user, ch, nil))
	r.Response.Transports = []string{"usb", "usb", "bogus", "nfc"}
	c, err := rp.VerifyRegistration(ch, r)
	if err != nil || !slicesEq(c.Transports, []string{"usb", "nfc"}) {
		t.Fatalf("%v %v", c, err)
	}
}
