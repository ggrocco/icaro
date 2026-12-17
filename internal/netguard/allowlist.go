package netguard

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// PrivatePrefix marks an allowlist entry whose host may resolve to a
// private, loopback, link-local or reserved address, such as a registry on
// the LAN: "private:registry.lan:5000" (ADR 0057).
const PrivatePrefix = "private:"

// Rule is one egress allowlist entry, [private:]host[:port] (ADR 0058).
// Host is a DNS name, "*.domain" (any subdomain of domain), or an IP
// address, with IPv6 in brackets ("[fd00::1]", "[fd00::1]:5000").
type Rule struct {
	// Host is lower case without a trailing dot; an IP address is in its
	// canonical form, IPv4-mapped IPv6 as plain IPv4.
	Host string
	// Port is the one port the entry allows, canonical; "" allows the
	// request kind's default port (the proxy's: 443 for CONNECT, 80 for
	// plain HTTP).
	Port string
	// Private lets the host resolve to an address IsBlocked refuses.
	Private bool
}

func ruleError(entry string) error {
	return fmt.Errorf("%q must be a hostname, an IP address or *.domain, optionally with :port (IPv6 in brackets) and a %s prefix", entry, PrivatePrefix)
}

// ParseRule parses an allowlist entry; letter case and surrounding space
// do not matter.
func ParseRule(entry string) (Rule, error) {
	s := strings.ToLower(strings.TrimSpace(entry))
	var r Rule
	if rest, ok := strings.CutPrefix(s, PrivatePrefix); ok {
		r.Private, s = true, rest
	}
	host := s
	switch {
	case strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"):
		host = s[1 : len(s)-1]
		if _, err := netip.ParseAddr(host); err != nil {
			return Rule{}, ruleError(entry)
		}
	case strings.Contains(s, ":"):
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			return Rule{}, ruleError(entry)
		}
		port, ok := canonicalPort(p)
		if !ok {
			return Rule{}, ruleError(entry)
		}
		host, r.Port = h, port
	}
	host = strings.TrimSuffix(host, ".")
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" {
			return Rule{}, ruleError(entry)
		}
		r.Host = a.Unmap().String()
		return r, nil
	}
	name, wild := strings.CutPrefix(host, "*.")
	if !validName(name) {
		return Rule{}, ruleError(entry)
	}
	r.Host = name
	if wild {
		r.Host = "*." + name
	}
	return r, nil
}

// AnyPublic is the entry that allows any public host on the request
// kind's default port. Only a computer profile accepts it (ADR 0053):
// ParseRule refuses it, ParseComputerRule reads it.
const AnyPublic = "*"

// ParseComputerRule parses a computer profile's egress entry: anything
// ParseRule accepts, or AnyPublic. AnyPublic takes no port and no
// private: prefix, so it never reaches a blocked address.
func ParseComputerRule(entry string) (Rule, error) {
	s := strings.ToLower(strings.TrimSpace(entry))
	if s == AnyPublic {
		return Rule{Host: AnyPublic}, nil
	}
	host := strings.TrimPrefix(s, PrivatePrefix)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == AnyPublic {
		return Rule{}, fmt.Errorf("%q: %s allows any public host and stands alone, with no port or %s prefix", entry, AnyPublic, PrivatePrefix)
	}
	return ParseRule(entry)
}

// ParseComputerAllowlist parses a computer profile's egress entries with
// ParseComputerRule; the first invalid one is an error.
func ParseComputerAllowlist(entries []string) (Allowlist, error) {
	return parseAllowlist(entries, ParseComputerRule)
}

// validName reports whether s is a DNS name: dot-separated labels of 1-63
// letters, digits, hyphens or underscores, 253 characters at most.
func validName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	return true
}

// canonicalPort returns s as a decimal port in 1-65535 without leading
// zeros.
func canonicalPort(s string) (string, bool) {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 {
		return "", false
	}
	return strconv.FormatUint(n, 10), true
}

// String is the entry in canonical form; ParseRule reads it back.
func (r Rule) String() string {
	s := r.Host
	switch {
	case r.Port != "":
		s = net.JoinHostPort(r.Host, r.Port)
	case strings.Contains(r.Host, ":"):
		s = "[" + r.Host + "]"
	}
	if r.Private {
		s = PrivatePrefix + s
	}
	return s
}

// Wildcard reports whether the rule is "*.domain".
func (r Rule) Wildcard() bool { return strings.HasPrefix(r.Host, "*.") }

// Any reports whether the rule is AnyPublic.
func (r Rule) Any() bool { return r.Host == AnyPublic }

// MatchHost reports whether host (a name or an IP address, as a request
// names it) is the rule's host, or a subdomain of a wildcard's domain. A
// wildcard never matches an IP address; AnyPublic matches every host, and
// the address guard then refuses the blocked ones.
func (r Rule) MatchHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if r.Any() {
		return h != ""
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().String() == r.Host
	}
	if suffix, ok := strings.CutPrefix(r.Host, "*"); ok {
		return len(h) > len(suffix) && strings.HasSuffix(h, suffix)
	}
	return h == r.Host
}

// Allowlist is a parsed egress allowlist.
type Allowlist []Rule

// ParseAllowlist parses every entry; the first invalid one is an error.
func ParseAllowlist(entries []string) (Allowlist, error) {
	return parseAllowlist(entries, ParseRule)
}

func parseAllowlist(entries []string, parse func(string) (Rule, error)) (Allowlist, error) {
	out := make(Allowlist, 0, len(entries))
	for _, e := range entries {
		r, err := parse(e)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Match returns the rule that allows host on port, where a rule without a
// port allows defaultPort only. A private rule is preferred, so a host
// listed both ways may reach private addresses.
func (a Allowlist) Match(host, port, defaultPort string) (Rule, bool) {
	port, ok := canonicalPort(port)
	if !ok {
		return Rule{}, false
	}
	var found Rule
	matched := false
	for _, r := range a {
		want := r.Port
		if want == "" {
			want = defaultPort
		}
		if want != port || !r.MatchHost(host) {
			continue
		}
		if r.Private {
			return r, true
		}
		if !matched {
			found, matched = r, true
		}
	}
	return found, matched
}

// Named returns a rule that names host, on whatever port, preferring a
// private one, so a refusal for the port can say which entry to add.
func (a Allowlist) Named(host string) (Rule, bool) {
	var found Rule
	matched := false
	for _, r := range a {
		if !r.MatchHost(host) {
			continue
		}
		if r.Private {
			return r, true
		}
		if !matched {
			found, matched = r, true
		}
	}
	return found, matched
}

// String joins the canonical entries with commas.
func (a Allowlist) String() string {
	parts := make([]string, len(a))
	for i, r := range a {
		parts[i] = r.String()
	}
	return strings.Join(parts, ",")
}
