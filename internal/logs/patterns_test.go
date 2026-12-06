package logs

import (
	"strings"
	"testing"
)

func TestRedactString(t *testing.T) {
	in := "token my-secret-value and ghp_abcdefghijklmnopqrstuvwxyz0123 xoxb-1234567890-abc glpat-abcdefghijklmnopqrstu Authorization: Bearer abcdefghijklmnop1234 short abc"
	out := RedactString(in, []string{"my-secret-value", "abc"})
	for _, leak := range []string{"my-secret-value", "ghp_", "xoxb-", "glpat-", "abcdefghijklmnop1234"} {
		if strings.Contains(out, leak) {
			t.Fatalf("%q leaked: %s", leak, out)
		}
	}
	if !strings.Contains(out, "Bearer ***") || !strings.Contains(out, "short abc") {
		t.Fatalf("over-redacted: %s", out)
	}
	for _, tok := range []string{"sk_" + "live_51HxQabcdefghijklmnop", "rk_" + "test_51HxQabcdefghijklmnop", "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----"} {
		if got := RedactString("k="+tok+" end", nil); got != "k=*** end" {
			t.Fatalf("%q: %q", tok, got)
		}
	}
	v := RedactValue(map[string]any{"a": []any{"x my-secret-value", 3}}, []string{"my-secret-value"})
	if v.(map[string]any)["a"].([]any)[0] != "x ***" {
		t.Fatalf("%v", v)
	}
}

// FindToken names a credential format without quoting it, so a refusal
// can say what it found (memory writes, 03-security).
func TestFindToken(t *testing.T) {
	for _, tc := range []struct{ in, name, at string }{
		{"push with ghp_abcdefghijklmnopqrstuvwxyz0123 now", "a GitHub token", "ghp_"},
		{"key sk-ant-abcdefghijklmnopqrstuvwxyz", "an OpenAI or Anthropic API key", "sk-ant-"},
		{"Authorization: Bearer abcdefghijklmnop1234", "an Authorization header value", "Bearer "},
		{"id AKIAABCDEFGHIJKLMNOP", "an AWS access key id", "AKIA"},
		{"x -----BEGIN EC PRIVATE KEY-----\nMHc\n-----END EC PRIVATE KEY-----", "a PEM private key", "-----BEGIN"},
	} {
		name, at := FindToken(tc.in)
		if name != tc.name || at < 0 || !strings.HasPrefix(tc.in[at:], tc.at) {
			t.Errorf("FindToken(%q) = %q at %d, want %q at %q", tc.in, name, at, tc.name, tc.at)
		}
	}
	if name, at := FindToken("token := next() and a bearer token in the keychain"); name != "" || at != -1 {
		t.Fatalf("no credential: %q at %d", name, at)
	}
	for _, p := range TokenPatterns {
		if p.Name == "" || p.Re == nil {
			t.Fatalf("every pattern is named: %+v", p)
		}
	}
}
