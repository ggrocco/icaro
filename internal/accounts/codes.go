package accounts

import (
	"crypto/rand"
	"encoding/base64"
	"strings"

	"icaro/internal/crypto"
)

// Code prefixes say what a code is at a glance.
const (
	enrollPrefix = "ice_"
	loginPrefix  = "icu_"
)

// recoveryAlphabet has no look-alike characters (no 0/o, 1/l/i).
const recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

func randomToken(prefix string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// newRecoveryCode is ten characters from recoveryAlphabet (about 49
// bits), shown as xxxxx-xxxxx.
func newRecoveryCode() string {
	var sb strings.Builder
	b := make([]byte, 1)
	for sb.Len() < 11 {
		if sb.Len() == 5 {
			sb.WriteByte('-')
			continue
		}
		_, _ = rand.Read(b)
		// Rejection sampling keeps the distribution uniform.
		if int(b[0]) >= 256-256%len(recoveryAlphabet) {
			continue
		}
		sb.WriteByte(recoveryAlphabet[int(b[0])%len(recoveryAlphabet)])
	}
	return sb.String()
}

// hashCode normalises a code as typed and hashes it. Prefixed codes are
// exact; recovery codes ignore case, spaces and dashes.
func hashCode(code string) string {
	code = strings.TrimSpace(code)
	if !strings.HasPrefix(code, enrollPrefix) && !strings.HasPrefix(code, loginPrefix) {
		code = strings.NewReplacer("-", "", " ", "").Replace(strings.ToLower(code))
	}
	return crypto.HashToken(code)
}
