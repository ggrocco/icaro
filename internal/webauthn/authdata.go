package webauthn

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Authenticator data flags (WebAuthn §6.1).
const (
	FlagUP byte = 0x01 // user present
	FlagUV byte = 0x04 // user verified
	FlagBE byte = 0x08 // backup eligible
	FlagBS byte = 0x10 // backed up
	FlagAT byte = 0x40 // attested credential data included
	FlagED byte = 0x80 // extension data included
)

// MaxCredentialIDLen is the longest credential ID WebAuthn allows.
const MaxCredentialIDLen = 1023

var errAuthData = errors.New("authenticator data")

// AuthData is parsed authenticator data.
type AuthData struct {
	RPIDHash  [32]byte
	Flags     byte
	SignCount uint32
	// Attested credential data, set when FlagAT is.
	AAGUID       []byte
	CredentialID []byte
	PublicKey    []byte // the COSE_Key, as sent
}

// Has reports whether every bit of f is set.
func (a *AuthData) Has(f byte) bool { return a.Flags&f == f }

// ParseAuthData parses authenticator data. Extensions, when present, must
// be one well-formed CBOR map that ends the data; their content is ignored.
func ParseAuthData(b []byte) (*AuthData, error) {
	if len(b) < 37 {
		return nil, fmt.Errorf("%w: %d bytes is too short", errAuthData, len(b))
	}
	a := &AuthData{Flags: b[32], SignCount: binary.BigEndian.Uint32(b[33:37])}
	copy(a.RPIDHash[:], b[:32])
	rest := b[37:]
	if a.Has(FlagAT) {
		if len(rest) < 18 {
			return nil, fmt.Errorf("%w: attested credential data is truncated", errAuthData)
		}
		a.AAGUID = append([]byte(nil), rest[:16]...)
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if n == 0 || n > MaxCredentialIDLen || n > len(rest) {
			return nil, fmt.Errorf("%w: bad credential ID length %d", errAuthData, n)
		}
		a.CredentialID = append([]byte(nil), rest[:n]...)
		rest = rest[n:]
		_, used, err := DecodePrefix(rest)
		if err != nil {
			return nil, fmt.Errorf("%w: credential public key: %w", errAuthData, err)
		}
		a.PublicKey = append([]byte(nil), rest[:used]...)
		rest = rest[used:]
	}
	if a.Has(FlagED) {
		v, used, err := DecodePrefix(rest)
		if err != nil {
			return nil, fmt.Errorf("%w: extensions: %w", errAuthData, err)
		}
		if _, ok := v.(map[any]any); !ok {
			return nil, fmt.Errorf("%w: extensions must be a map", errAuthData)
		}
		rest = rest[used:]
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: %d trailing bytes", errAuthData, len(rest))
	}
	return a, nil
}
