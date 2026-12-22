package webauthn

import "testing"

// FuzzDecodeCBOR: the decoder never panics, and what it accepts it
// consumes exactly.
func FuzzDecodeCBOR(f *testing.F) {
	for _, s := range []string{"00", "a201820102616140", "9f", "5b ffffffffffffffff", "f97c00", "818181818100"} {
		f.Add(mustHex(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, n, err := DecodePrefix(b)
		if err == nil && (n <= 0 || n > len(b)) {
			t.Fatalf("consumed %d of %d", n, len(b))
		}
		_, _ = Decode(b)
		_, _ = ParsePublicKey(b)
	})
}

// FuzzParseAuthData: authenticator data from a browser never panics the
// parser, and a parsed credential ID respects the length cap.
func FuzzParseAuthData(f *testing.F) {
	base := make([]byte, 37)
	base[32] = FlagUP | FlagUV | FlagAT
	seed := append(append(append([]byte(nil), base...), make([]byte, 16)...), 0, 1, 7, 0xa0)
	f.Add(seed)
	f.Add(base[:37])
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := ParseAuthData(b)
		if err == nil && len(a.CredentialID) > MaxCredentialIDLen {
			t.Fatalf("credential ID of %d bytes", len(a.CredentialID))
		}
	})
}
