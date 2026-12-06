package logs

import (
	"regexp"
	"sort"
	"strings"
)

// TokenPattern is a well-known credential format.
type TokenPattern struct {
	// Name says what a match is ("a GitHub token"), for messages that
	// must not quote the value.
	Name string
	Re   *regexp.Regexp
}

// TokenPatterns match well-known credential formats so they are redacted
// even when the value was never registered as a secret.
var TokenPatterns = []TokenPattern{
	{"a GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`)},
	{"a GitHub fine-grained token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`)},
	{"a GitLab token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`)},
	{"a Slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`)},
	{"an OpenAI or Anthropic API key", regexp.MustCompile(`\bsk-(?:ant-)?[A-Za-z0-9_-]{20,}\b`)},
	{"a Linear API key", regexp.MustCompile(`\blin_(?:api|oauth)_[A-Za-z0-9]{20,}\b`)},
	{"a Sentry token", regexp.MustCompile(`\bsntrys_[A-Za-z0-9+/=_-]{20,}\b`)},
	{"an Authorization header value", regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{16,}`)},
	{"an AWS access key id", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"a Stripe secret or restricted key", regexp.MustCompile(`\b[rs]k_(?:live|test)_[A-Za-z0-9]{16,}\b`)},
	{"a PEM private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)-----END [A-Z ]*PRIVATE KEY-----`)},
}

// FindToken reports the first token pattern that matches s: its name and
// the byte offset of the match, or "" and -1.
func FindToken(s string) (name string, at int) {
	for _, p := range TokenPatterns {
		if loc := p.Re.FindStringIndex(s); loc != nil {
			return p.Name, loc[0]
		}
	}
	return "", -1
}

// RedactString replaces every known secret value (6+ characters) and every
// token pattern match in s with Redacted.
func RedactString(s string, secrets []string) string {
	vals := make([]string, 0, len(secrets))
	for _, v := range secrets {
		if len(v) >= MinSecretLen {
			vals = append(vals, v)
		}
	}
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		s = strings.ReplaceAll(s, v, Redacted)
	}
	for _, p := range TokenPatterns {
		s = p.Re.ReplaceAllStringFunc(s, func(m string) string {
			// Keep the scheme word of an Authorization value readable.
			if i := strings.IndexAny(m, " \t"); i > 0 && (strings.EqualFold(m[:i], "bearer") || strings.EqualFold(m[:i], "basic")) {
				return m[:i+1] + Redacted
			}
			return Redacted
		})
	}
	return s
}

// RedactValue applies RedactString to every string inside a JSON-like value.
func RedactValue(v any, secrets []string) any {
	switch x := v.(type) {
	case string:
		return RedactString(x, secrets)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = RedactValue(val, secrets)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = RedactValue(val, secrets)
		}
		return out
	}
	return v
}
