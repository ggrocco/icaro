package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
)

// COSE algorithm identifiers the daemon accepts (ADR 0062).
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// Algorithms lists the accepted algorithms in order of preference.
var Algorithms = []int64{AlgES256, AlgEdDSA, AlgRS256}

// COSE key parameters (RFC 9052, RFC 9053).
const (
	coseKty = 1
	coseAlg = 3
	coseCrv = -1 // EC2/OKP curve; RSA n
	coseX   = -2 // EC2/OKP x;      RSA e
	coseY   = -3

	ktyOKP = 1
	ktyEC2 = 2
	ktyRSA = 3

	crvP256    = 1
	crvEd25519 = 6

	minRSABits = 2048
	maxRSABits = 8192
)

// errKey wraps every refused public key.
var errKey = errors.New("public key")

// PublicKey is a parsed COSE public key.
type PublicKey struct {
	Alg int64
	key crypto.PublicKey
}

// ParsePublicKey parses a COSE_Key of an accepted algorithm.
func ParsePublicKey(cose []byte) (*PublicKey, error) {
	v, err := Decode(cose)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errKey, err)
	}
	m, ok := v.(map[any]any)
	if !ok {
		return nil, fmt.Errorf("%w: not a map", errKey)
	}
	kty, ok1 := m[int64(coseKty)].(int64)
	alg, ok2 := m[int64(coseAlg)].(int64)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("%w: kty and alg are required", errKey)
	}
	switch {
	case kty == ktyEC2 && alg == AlgES256:
		if crv, _ := m[int64(coseCrv)].(int64); crv != crvP256 {
			return nil, fmt.Errorf("%w: ES256 needs curve P-256", errKey)
		}
		x, _ := m[int64(coseX)].([]byte)
		y, _ := m[int64(coseY)].([]byte)
		if len(x) != 32 || len(y) != 32 {
			return nil, fmt.Errorf("%w: P-256 coordinates must be 32 bytes", errKey)
		}
		pt := append(append([]byte{4}, x...), y...)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pt)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errKey, err)
		}
		return &PublicKey{Alg: alg, key: pub}, nil
	case kty == ktyOKP && alg == AlgEdDSA:
		if crv, _ := m[int64(coseCrv)].(int64); crv != crvEd25519 {
			return nil, fmt.Errorf("%w: EdDSA needs curve Ed25519", errKey)
		}
		x, _ := m[int64(coseX)].([]byte)
		if len(x) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: Ed25519 key must be 32 bytes", errKey)
		}
		return &PublicKey{Alg: alg, key: ed25519.PublicKey(x)}, nil
	case kty == ktyRSA && alg == AlgRS256:
		n, _ := m[int64(coseCrv)].([]byte)
		e, _ := m[int64(coseX)].([]byte)
		pub, err := rsaKey(n, e)
		if err != nil {
			return nil, err
		}
		return &PublicKey{Alg: alg, key: pub}, nil
	}
	return nil, fmt.Errorf("%w: unsupported key type %d with algorithm %d", errKey, kty, alg)
}

func rsaKey(n, e []byte) (*rsa.PublicKey, error) {
	if len(e) == 0 || len(e) > 4 {
		return nil, fmt.Errorf("%w: bad RSA exponent", errKey)
	}
	var exp int64
	for _, b := range e {
		exp = exp<<8 | int64(b)
	}
	if exp < 3 || exp%2 == 0 {
		return nil, fmt.Errorf("%w: bad RSA exponent", errKey)
	}
	mod := new(big.Int).SetBytes(n)
	if bits := mod.BitLen(); bits < minRSABits || bits > maxRSABits {
		return nil, fmt.Errorf("%w: RSA modulus must be %d to %d bits", errKey, minRSABits, maxRSABits)
	}
	return &rsa.PublicKey{N: mod, E: int(exp)}, nil
}

// errSignature is a signature that does not verify.
var errSignature = errors.New("signature does not verify")

// Verify checks sig over msg.
func (k *PublicKey) Verify(msg, sig []byte) error {
	return verifyWith(k.Alg, k.key, msg, sig)
}

// verifyWith checks sig over msg with a key of alg; packed attestation
// uses it with a certificate's key.
func verifyWith(alg int64, key crypto.PublicKey, msg, sig []byte) error {
	sum := sha256.Sum256(msg)
	ok := false
	switch alg {
	case AlgES256:
		if pub, isEC := key.(*ecdsa.PublicKey); isEC && pub.Curve == elliptic.P256() {
			ok = ecdsa.VerifyASN1(pub, sum[:], sig)
		}
	case AlgEdDSA:
		if pub, isEd := key.(ed25519.PublicKey); isEd {
			ok = ed25519.Verify(pub, msg, sig)
		}
	case AlgRS256:
		if pub, isRSA := key.(*rsa.PublicKey); isRSA {
			ok = rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil
		}
	}
	if !ok {
		return errSignature
	}
	return nil
}
