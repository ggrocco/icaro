package netguard

import (
	"strings"
	"testing"
)

func TestParseRule(t *testing.T) {
	for in, want := range map[string]Rule{
		"api.anthropic.com":         {Host: "api.anthropic.com"},
		" API.Anthropic.com. ":      {Host: "api.anthropic.com"},
		"*.npmjs.org":               {Host: "*.npmjs.org"},
		"registry.corp:5000":        {Host: "registry.corp", Port: "5000"},
		"github.com:0022":           {Host: "github.com", Port: "22"},
		"private:registry.corp":     {Host: "registry.corp", Private: true},
		"PRIVATE:*.corp.example:80": {Host: "*.corp.example", Port: "80", Private: true},
		"intranet":                  {Host: "intranet"},
		"under_score.example":       {Host: "under_score.example"},
		"10.0.0.5":                  {Host: "10.0.0.5"},
		"private:172.17.0.1:8080":   {Host: "172.17.0.1", Port: "8080", Private: true},
		"[fd00::1]":                 {Host: "fd00::1"},
		"[FD00:0::1]:5000":          {Host: "fd00::1", Port: "5000"},
		"::ffff:10.0.0.1":           {}, // bare IPv6 is ambiguous with a port: invalid
		"[::ffff:10.0.0.1]":         {Host: "10.0.0.1"},
	} {
		got, err := ParseRule(in)
		if want == (Rule{}) {
			if err == nil {
				t.Errorf("%q: want an error, got %+v", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  ", "private:", "*", "*.", "a*b.example", "*.*.example", "https://x", "a/b", "a b",
		"host:", "host:0", "host:65536", "host:+443", "host:https", ":443", "[]", "[not-ip]", "[fe80::1%eth0]", "a..b", ".example",
		"private:private:x", strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 127) + "aa"} {
		if r, err := ParseRule(bad); err == nil {
			t.Errorf("%q: want an error, got %+v", bad, r)
		} else if !strings.Contains(err.Error(), "hostname") {
			t.Errorf("%q: the error names the expected form: %v", bad, err)
		}
	}
}

func TestRuleString(t *testing.T) {
	for in, want := range map[string]string{
		"API.example.com":        "api.example.com",
		"private:x.example:5000": "private:x.example:5000",
		"[fd00::1]":              "[fd00::1]",
		"private:[fd00::1]:443":  "private:[fd00::1]:443",
		"*.npmjs.org":            "*.npmjs.org",
	} {
		r, err := ParseRule(in)
		if err != nil || r.String() != want {
			t.Errorf("%q: %q %v, want %q", in, r.String(), err, want)
		}
		// The canonical form parses back to the same rule.
		if back, err := ParseRule(r.String()); err != nil || back != r {
			t.Errorf("%q: round trip %+v %v", in, back, err)
		}
	}
}

func TestRuleMatchHost(t *testing.T) {
	rule := func(s string) Rule {
		r, err := ParseRule(s)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		rule, host string
		want       bool
	}{
		{"api.anthropic.com", "api.anthropic.com", true},
		{"api.anthropic.com", "API.anthropic.com.", true},
		{"api.anthropic.com", "x.api.anthropic.com", false},
		{"api.anthropic.com", "anthropic.com", false},
		{"*.npmjs.org", "registry.npmjs.org", true},
		{"*.npmjs.org", "a.b.npmjs.org", true},
		{"*.npmjs.org", "npmjs.org", false},
		{"*.npmjs.org", "evilnpmjs.org", false},
		{"*.npmjs.org", ".npmjs.org", false},
		// A wildcard names DNS subdomains, never an IP address.
		{"*.0.0.1", "127.0.0.1", false},
		{"10.0.0.5", "10.0.0.5", true},
		{"10.0.0.5", "::ffff:10.0.0.5", true},
		{"[fd00::1]", "FD00:0:0::1", true},
		{"[fd00::1]", "fd00::2", false},
		{"[fd00::1]", "fe80::1%eth0", false},
	} {
		if got := rule(c.rule).MatchHost(c.host); got != c.want {
			t.Errorf("%s vs %s: got %v", c.rule, c.host, got)
		}
	}
	if !rule("*.npmjs.org").Wildcard() || rule("npmjs.org").Wildcard() {
		t.Fatal("Wildcard")
	}
}

func TestAllowlistMatch(t *testing.T) {
	if _, err := ParseAllowlist([]string{"ok.example", "a/b"}); err == nil || !strings.Contains(err.Error(), `"a/b"`) {
		t.Fatalf("a bad entry is an error naming it: %v", err)
	}
	al, err := ParseAllowlist([]string{"api.example.com", "alt.example.com:8443", "both.example.com", "private:both.example.com", "*.npmjs.org", "private:intranet:5000"})
	if err != nil {
		t.Fatal(err)
	}
	if al.String() != "api.example.com,alt.example.com:8443,both.example.com,private:both.example.com,*.npmjs.org,private:intranet:5000" {
		t.Fatalf("String: %s", al)
	}
	for _, c := range []struct {
		host, port, def string
		ok, private     bool
	}{
		// An entry without a port allows the request kind's default port only.
		{"api.example.com", "443", "443", true, false},
		{"api.example.com", "80", "80", true, false},
		{"api.example.com", "0443", "443", true, false},
		{"api.example.com", "80", "443", false, false},
		{"api.example.com", "22", "443", false, false},
		{"api.example.com", "8443", "443", false, false},
		{"api.example.com", "https", "443", false, false},
		// An entry with a port allows that port only, for either kind.
		{"alt.example.com", "8443", "443", true, false},
		{"alt.example.com", "8443", "80", true, false},
		{"alt.example.com", "443", "443", false, false},
		{"registry.npmjs.org", "443", "443", true, false},
		// The private opt-in wins over a plain entry for the same host.
		{"both.example.com", "443", "443", true, true},
		{"intranet", "5000", "443", true, true},
		{"intranet", "443", "443", false, false},
		{"other.example.com", "443", "443", false, false},
	} {
		r, ok := al.Match(c.host, c.port, c.def)
		if ok != c.ok || r.Private != c.private {
			t.Errorf("%s:%s (default %s): got %+v %v", c.host, c.port, c.def, r, ok)
		}
	}
	for host, want := range map[string]string{"api.example.com": "api.example.com", "alt.example.com": "alt.example.com:8443",
		"both.example.com": "private:both.example.com", "intranet": "private:intranet:5000", "x.npmjs.org": "*.npmjs.org"} {
		if r, ok := al.Named(host); !ok || r.String() != want {
			t.Errorf("Named(%s): %v %v, want %s", host, r, ok, want)
		}
	}
	if _, ok := al.Named("other.example.com"); ok {
		t.Fatal("Named names only a listed host")
	}
	var empty Allowlist
	if _, ok := empty.Match("a", "443", "443"); ok || empty.String() != "" {
		t.Fatal("an empty allowlist allows nothing")
	}
}

func TestParseComputerRule(t *testing.T) {
	for _, in := range []string{"*", " * "} {
		r, err := ParseComputerRule(in)
		if err != nil || !r.Any() || r.Private || r.Port != "" || r.String() != AnyPublic || r.Wildcard() {
			t.Errorf("%q: got %+v (%q), %v", in, r, r.String(), err)
		}
	}
	// Everything else reads as ParseRule reads it.
	for _, in := range []string{"api.example.com", "private:billing.lan:443", "*.vendor-cdn.com", "[fd00::1]:5000"} {
		want, _ := ParseRule(in)
		if got, err := ParseComputerRule(in); err != nil || got != want || got.Any() {
			t.Errorf("%q: got %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"private:*", "*:443", "PRIVATE:*:8443", "*:"} {
		if _, err := ParseComputerRule(bad); err == nil || !strings.Contains(err.Error(), "stands alone") {
			t.Errorf("%q: want the stand-alone error, got %v", bad, err)
		}
	}
	for _, bad := range []string{"", "**", "*.", "https://x"} {
		if _, err := ParseComputerRule(bad); err == nil || !strings.Contains(err.Error(), "hostname") {
			t.Errorf("%q: want ParseRule's error, got %v", bad, err)
		}
	}
}

func TestAnyPublicMatch(t *testing.T) {
	a, err := ParseComputerAllowlist([]string{"*", "private:billing.lan"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, port  string
		ok, private bool
	}{
		{"example.com", "443", true, false},
		{"EXAMPLE.com.", "443", true, false},
		{"93.184.216.34", "443", true, false},
		{"example.com", "8443", false, false},
		{"billing.lan", "443", true, true},
		{"", "443", false, false},
		{".", "443", false, false},
	} {
		r, ok := a.Match(tc.host, tc.port, "443")
		if ok != tc.ok || r.Private != tc.private {
			t.Errorf("%s:%s: got %+v %v, want ok=%v private=%v", tc.host, tc.port, r, ok, tc.ok, tc.private)
		}
	}
	if _, err := ParseComputerAllowlist([]string{"*", "private:*"}); err == nil {
		t.Error("private:* parsed")
	}
	if _, err := ParseAllowlist([]string{"*"}); err == nil {
		t.Error("an agent allowlist accepted *")
	}
}
