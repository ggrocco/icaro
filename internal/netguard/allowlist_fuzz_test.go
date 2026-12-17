package netguard

import (
	"net/netip"
	"strings"
	"testing"
)

// FuzzParseRule: an entry that parses has a canonical form that parses
// back to the same rule, and matching a request's host and port (which
// the agent controls) never panics, matches only the rule's host, and
// never matches an IP address with a wildcard.
func FuzzParseRule(f *testing.F) {
	for _, s := range []string{"api.anthropic.com", "*.npmjs.org", "private:registry.corp:5000", "[fd00::1]:443", "[::ffff:10.0.0.1]",
		"10.0.0.5", "PRIVATE:*.corp.example.:0443", "https://x", "::1", "[a.example]:80", "private:private:x",
		"*", " * ", "private:*", "*:443", "**"} {
		f.Add(s, "registry.npmjs.org", "443")
		f.Add(s, "10.0.0.5", "0443")
	}
	f.Fuzz(func(t *testing.T, entry, host, port string) {
		// A computer profile's grammar is ParseRule's plus AnyPublic alone
		// (ADR 0053).
		r, err := ParseComputerRule(entry)
		plain, perr := ParseRule(entry)
		switch {
		case perr == nil && (err != nil || r != plain):
			t.Fatalf("%q: ParseRule gives %+v, ParseComputerRule %+v, %v", entry, plain, r, err)
		case perr != nil && err == nil && (!r.Any() || r.Private || r.Port != ""):
			t.Fatalf("%q: only a bare %s extends ParseRule, got %+v", entry, AnyPublic, r)
		case err != nil:
			return
		}
		back, err := ParseComputerRule(r.String())
		if err != nil || back != r {
			t.Fatalf("%q: %+v renders as %q, which parses as %+v, %v", entry, r, r.String(), back, err)
		}
		got, ok := Allowlist{r}.Match(host, port, "443")
		if ok && (got != r || !r.MatchHost(host)) {
			t.Fatalf("%q matched %s:%s as %+v", entry, host, port, got)
		}
		if _, err := netip.ParseAddr(strings.ToLower(strings.TrimSuffix(host, "."))); err == nil && r.Wildcard() && r.MatchHost(host) {
			t.Fatalf("wildcard %q matched the address %q", entry, host)
		}
	})
}
