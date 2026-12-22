package accounts

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"icaro/internal/crypto"
)

// RFC 6238 appendix B, SHA-1, cut to 6 digits.
func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totpCode(secret, totpStep(time.Unix(unix, 0))); got != want {
			t.Fatalf("t=%d: %s, want %s", unix, got, want)
		}
	}
}

func TestCheckTOTP(t *testing.T) {
	secret := newTOTPSecret()
	now := time.Unix(1_800_000_000, 0)
	cur := totpStep(now)
	for _, d := range []int64{-1, 0, 1} {
		step, ok := checkTOTP(secret, totpCode(secret, cur+d), now, 0)
		if !ok || step != cur+d {
			t.Fatalf("skew %d: %d %v", d, step, ok)
		}
	}
	if _, ok := checkTOTP(secret, totpCode(secret, cur+2), now, 0); ok {
		t.Fatal("two steps ahead accepted")
	}
	if _, ok := checkTOTP(secret, totpCode(secret, cur), now, cur); ok {
		t.Fatal("replayed step accepted")
	}
	c := totpCode(secret, cur)
	if _, ok := checkTOTP(secret, c[:3]+" "+c[3:], now, 0); !ok {
		t.Fatal("spaces must be ignored")
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		if _, ok := checkTOTP(secret, bad, now, 0); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestTOTPURI(t *testing.T) {
	u := totpURI("Ícaro", "alice", []byte("12345678901234567890"))
	if !strings.HasPrefix(u, "otpauth://totp/%C3%8Dcaro:alice?") || !strings.Contains(u, "secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ") ||
		!strings.Contains(u, "digits=6") || !strings.Contains(u, "period=30") || !strings.Contains(u, "algorithm=SHA1") {
		t.Fatal(u)
	}
}

func TestCodes(t *testing.T) {
	re := regexp.MustCompile(`^[` + recoveryAlphabet + `]{5}-[` + recoveryAlphabet + `]{5}$`)
	seen := map[string]bool{}
	for range 200 {
		c := newRecoveryCode()
		if !re.MatchString(c) || seen[c] {
			t.Fatalf("recovery code %q", c)
		}
		seen[c] = true
	}
	if hashCode(" ABCDE-fghjk ") != hashCode("abcdefghjk") || hashCode("abcde fghjk") != crypto.HashToken("abcdefghjk") {
		t.Fatal("recovery codes must ignore case, spaces and dashes")
	}
	tok := randomToken(loginPrefix)
	if hashCode(" "+tok+" ") != crypto.HashToken(tok) || hashCode(strings.ToUpper(tok)) == crypto.HashToken(tok) {
		t.Fatal("prefixed codes are exact")
	}
}
