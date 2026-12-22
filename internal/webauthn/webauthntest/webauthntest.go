// Package webauthntest is a software authenticator for tests: it answers
// the daemon's create() and get() options the way a browser and a passkey
// would, with knobs for producing the malformed responses the verifier
// must refuse. Never use it outside tests.
package webauthntest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"

	"icaro/internal/webauthn"
)

// Authenticator holds passkeys for one RP.
type Authenticator struct {
	RPID   string
	Origin string
	Alg    int64
	// Format is the attestation format: "none" (default) or "packed"
	// (self attestation).
	Format string
	// Flags are the authenticator data flags; New sets UP|UV.
	Flags byte
	// Counter is the next sign count; Step is added after each use. A
	// synced passkey keeps both at zero.
	Counter, Step uint32

	creds []*cred
}

type cred struct {
	id     []byte
	handle []byte
	signer crypto.Signer
	alg    int64
}

// New returns an authenticator for rpID that reports origin, with a key
// of alg for each credential it creates.
func New(rpID, origin string, alg int64) *Authenticator {
	return &Authenticator{RPID: rpID, Origin: origin, Alg: alg, Format: "none", Flags: webauthn.FlagUP | webauthn.FlagUV, Counter: 1, Step: 1}
}

// Create answers creation options with a new credential.
func (a *Authenticator) Create(o webauthn.CreationOptions) *webauthn.RegistrationResponse {
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	c := &cred{id: id, handle: o.User.ID, alg: a.Alg, signer: newKey(a.Alg)}
	a.creds = append(a.creds, c)
	cdj := ClientData("webauthn.create", o.Challenge, a.Origin)
	auth := a.authData(webauthn.FlagAT)
	auth = append(auth, make([]byte, 16)...)                    // AAGUID
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(id))) //nolint:gosec // G115: a credential ID is 32 bytes
	auth = append(auth, id...)
	auth = append(auth, COSEKey(c.signer.Public(), c.alg)...)
	stmt := map[any]any{}
	if a.Format == "packed" {
		sum := sha256.Sum256(cdj)
		stmt = map[any]any{"alg": c.alg, "sig": sign(c, append(append([]byte(nil), auth...), sum[:]...))}
	}
	att := Encode(map[any]any{"fmt": a.Format, "attStmt": stmt, "authData": auth})
	r := &webauthn.RegistrationResponse{ID: base64.RawURLEncoding.EncodeToString(id), RawID: id, Type: "public-key"}
	r.Response.ClientDataJSON, r.Response.AttestationObject = cdj, att
	r.Response.Transports = []string{"internal", "hybrid"}
	return r
}

// Get answers request options with the most recently created credential.
func (a *Authenticator) Get(o webauthn.RequestOptions) *webauthn.AssertionResponse {
	if len(a.creds) == 0 {
		panic("webauthntest: no credential")
	}
	c := a.creds[len(a.creds)-1]
	cdj := ClientData("webauthn.get", o.Challenge, a.Origin)
	auth := a.authData(0)
	sum := sha256.Sum256(cdj)
	r := &webauthn.AssertionResponse{ID: base64.RawURLEncoding.EncodeToString(c.id), RawID: c.id, Type: "public-key"}
	r.Response.ClientDataJSON, r.Response.AuthenticatorData = cdj, auth
	r.Response.Signature = sign(c, append(append([]byte(nil), auth...), sum[:]...))
	r.Response.UserHandle = c.handle
	return r
}

// Resign recomputes an assertion's signature after a test changed its
// authenticator or client data.
func (a *Authenticator) Resign(r *webauthn.AssertionResponse) {
	c := a.creds[len(a.creds)-1]
	sum := sha256.Sum256(r.Response.ClientDataJSON)
	r.Response.Signature = sign(c, append(append([]byte(nil), r.Response.AuthenticatorData...), sum[:]...))
}

func (a *Authenticator) authData(extra byte) []byte {
	h := sha256.Sum256([]byte(a.RPID))
	b := append([]byte(nil), h[:]...)
	b = append(b, a.Flags|extra)
	b = binary.BigEndian.AppendUint32(b, a.Counter)
	a.Counter += a.Step
	return b
}

// ClientData is clientDataJSON for a ceremony.
func ClientData(typ string, challenge []byte, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": base64.RawURLEncoding.EncodeToString(challenge), "origin": origin, "crossOrigin": false})
	return b
}

func newKey(alg int64) crypto.Signer {
	switch alg {
	case webauthn.AlgEdDSA:
		_, k, _ := ed25519.GenerateKey(rand.Reader)
		return k
	case webauthn.AlgRS256:
		k, _ := rsa.GenerateKey(rand.Reader, 2048)
		return k
	}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	return k
}

func sign(c *cred, msg []byte) []byte {
	if c.alg == webauthn.AlgEdDSA {
		s, _ := c.signer.Sign(rand.Reader, msg, crypto.Hash(0))
		return s
	}
	sum := sha256.Sum256(msg)
	s, _ := c.signer.Sign(rand.Reader, sum[:], crypto.SHA256)
	return s
}

// COSEKey encodes pub as a COSE_Key of alg.
func COSEKey(pub crypto.PublicKey, alg int64) []byte {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		b, _ := k.Bytes()
		return Encode(map[any]any{int64(1): int64(2), int64(3): alg, int64(-1): int64(1), int64(-2): b[1:33], int64(-3): b[33:]})
	case ed25519.PublicKey:
		return Encode(map[any]any{int64(1): int64(1), int64(3): alg, int64(-1): int64(6), int64(-2): []byte(k)})
	case *rsa.PublicKey:
		return Encode(map[any]any{int64(1): int64(3), int64(3): alg, int64(-1): k.N.Bytes(), int64(-2): big.NewInt(int64(k.E)).Bytes()})
	}
	panic(fmt.Sprintf("webauthntest: unsupported key %T", pub))
}

// Encode encodes int64, int, []byte, string, bool, nil, []any and
// map[any]any as CBOR, with map keys in a fixed order.
func Encode(v any) []byte {
	switch x := v.(type) {
	case int:
		return Encode(int64(x))
	case int64:
		if x >= 0 {
			return head(0, uint64(x))
		}
		return head(1, uint64(-1-x))
	case []byte:
		return append(head(2, uint64(len(x))), x...)
	case string:
		return append(head(3, uint64(len(x))), x...)
	case []any:
		b := head(4, uint64(len(x)))
		for _, e := range x {
			b = append(b, Encode(e)...)
		}
		return b
	case map[any]any:
		keys := make([][]byte, 0, len(x))
		vals := map[string]any{}
		for k, e := range x {
			kb := Encode(k)
			keys = append(keys, kb)
			vals[string(kb)] = e
		}
		sort.Slice(keys, func(i, j int) bool { return string(keys[i]) < string(keys[j]) })
		b := head(5, uint64(len(x)))
		for _, kb := range keys {
			b = append(append(b, kb...), Encode(vals[string(kb)])...)
		}
		return b
	case bool:
		if x {
			return []byte{0xf5}
		}
		return []byte{0xf4}
	case nil:
		return []byte{0xf6}
	}
	panic(fmt.Sprintf("webauthntest: cannot encode %T", v))
}

func head(major byte, n uint64) []byte {
	m := major << 5
	switch {
	case n < 24:
		return []byte{m | byte(n)}
	case n <= 0xff:
		return []byte{m | 24, byte(n)}
	case n <= 0xffff:
		return binary.BigEndian.AppendUint16([]byte{m | 25}, uint16(n))
	case n <= 0xffffffff:
		return binary.BigEndian.AppendUint32([]byte{m | 26}, uint32(n))
	}
	return binary.BigEndian.AppendUint64([]byte{m | 27}, n)
}
