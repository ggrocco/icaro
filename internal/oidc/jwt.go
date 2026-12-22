package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// The JWS algorithms an ID token may be signed with. "none" and the
// HMAC algorithms (keyed with the client secret) are refused.
const (
	AlgRS256 = "RS256"
	AlgES256 = "ES256"
)

// MaxTokenLen caps an ID token before it is parsed.
const MaxTokenLen = 16 << 10

// JWT is a parsed, not yet verified, compact JWS.
type JWT struct {
	Header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	Payload []byte
	signed  []byte // header.payload, the signing input
	sig     []byte
}

// ParseJWT splits and decodes a compact JWS. It checks the shape only;
// Verify checks the signature.
func ParseJWT(raw string) (*JWT, error) {
	if len(raw) > MaxTokenLen {
		return nil, invalid("token longer than %d bytes", MaxTokenLen)
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, invalid("token is not a compact JWS")
	}
	var t JWT
	h, err := b64(parts[0])
	if err != nil {
		return nil, invalid("header: %v", err)
	}
	if err := json.Unmarshal(h, &t.Header); err != nil {
		return nil, invalid("header: %v", err)
	}
	if t.Payload, err = b64(parts[1]); err != nil {
		return nil, invalid("payload: %v", err)
	}
	if !json.Valid(t.Payload) {
		return nil, invalid("payload is not JSON")
	}
	if t.sig, err = b64(parts[2]); err != nil {
		return nil, invalid("signature: %v", err)
	}
	t.signed = []byte(parts[0] + "." + parts[1])
	return &t, nil
}

func b64(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(s)
}

// JWK is one key of a JSON Web Key Set.
type JWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// JWKS is a JSON Web Key Set.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// key picks the key that verifies t: by kid, or the only key of the
// right type when the token names none.
func (s *JWKS) key(t *JWT) (*JWK, error) {
	kty := map[string]string{AlgRS256: "RSA", AlgES256: "EC"}[t.Header.Alg]
	if kty == "" {
		return nil, invalid("token algorithm %q is not accepted", t.Header.Alg)
	}
	var found *JWK
	n := 0
	for i := range s.Keys {
		k := &s.Keys[i]
		if k.Kty != kty || (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != t.Header.Alg) {
			continue
		}
		if t.Header.Kid != "" {
			if k.Kid == t.Header.Kid {
				return k, nil
			}
			continue
		}
		found = k
		n++
	}
	if n == 1 {
		return found, nil
	}
	return nil, invalid("no signing key %q in the provider's key set", t.Header.Kid)
}

// Verify checks t's signature against the key set.
func (t *JWT) Verify(set *JWKS) error {
	k, err := set.key(t)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(t.signed)
	switch t.Header.Alg {
	case AlgRS256:
		pub, err := rsaKey(k)
		if err != nil {
			return err
		}
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], t.sig); err != nil {
			return invalid("bad signature")
		}
	default: // AlgES256, the only other one key() accepts
		pub, err := ecKey(k)
		if err != nil {
			return err
		}
		// JWS ES256 signatures are r||s, 32 bytes each (RFC 7518 3.4).
		if len(t.sig) != 64 {
			return invalid("bad signature")
		}
		r, s := new(big.Int).SetBytes(t.sig[:32]), new(big.Int).SetBytes(t.sig[32:])
		if !ecdsa.Verify(pub, digest[:], r, s) {
			return invalid("bad signature")
		}
	}
	return nil
}

func rsaKey(k *JWK) (*rsa.PublicKey, error) {
	n, err := b64(k.N)
	if err != nil || len(n) == 0 {
		return nil, invalid("RSA key %q: bad modulus", k.Kid)
	}
	e, err := b64(k.E)
	if err != nil || len(e) == 0 || len(e) > 4 {
		return nil, invalid("RSA key %q: bad exponent", k.Kid)
	}
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	if pub.N.BitLen() < 2048 {
		return nil, invalid("RSA key %q is shorter than 2048 bits", k.Kid)
	}
	if pub.E < 3 || pub.E%2 == 0 {
		return nil, invalid("RSA key %q: bad exponent", k.Kid)
	}
	return pub, nil
}

func ecKey(k *JWK) (*ecdsa.PublicKey, error) {
	if k.Crv != "P-256" {
		return nil, invalid("EC key %q: curve %q is not accepted", k.Kid, k.Crv)
	}
	x, err1 := b64(k.X)
	y, err2 := b64(k.Y)
	if err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
		return nil, invalid("EC key %q: bad point", k.Kid)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
	if err != nil {
		return nil, invalid("EC key %q: %v", k.Kid, err)
	}
	return pub, nil
}

// ErrInvalid wraps every refusal of a token, a key or a provider answer.
var ErrInvalid = errors.New("oidc: invalid")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}
