package computer

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// secretParam matches query and fragment parameter names that look like
// they carry a secret (ADR 0054): their values never reach the agent, the
// log or the store.
var secretParam = regexp.MustCompile(`(?i)^(code|sig|key|otp|sid|state|nonce)$|token|passw|pwd|secret|session|signature|api[-_]?key|auth|credential|^x-amz-`)

// RedactURL is u as the agent and the browser log see it: without
// userinfo, and with the values of secret-looking query and fragment
// parameters replaced by [redacted]. Text that is not a URL is returned
// with any query and fragment dropped.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		cut, _, _ := strings.Cut(raw, "?")
		cut, _, _ = strings.Cut(cut, "#")
		return cut
	}
	u.User = nil
	if u.RawQuery != "" {
		u.RawQuery = redactParams(u.RawQuery)
	}
	if u.Fragment != "" && strings.Contains(u.Fragment, "=") {
		u.RawFragment = redactParams(u.EscapedFragment())
		u.Fragment, _ = url.PathUnescape(u.RawFragment)
	}
	return u.String()
}

// redactParams redacts the secret-looking parameters of an encoded query,
// keeping the order and the others as they were.
func redactParams(q string) string {
	parts := strings.Split(q, "&")
	for i, p := range parts {
		name, _, hasValue := strings.Cut(p, "=")
		dec, err := url.QueryUnescape(name)
		if err != nil {
			dec = name
		}
		if hasValue && secretParam.MatchString(dec) {
			parts[i] = name + "=[redacted]"
		}
	}
	return strings.Join(parts, "&")
}

// CleanURL is u as a tab's state keeps it (ADR 0053): without userinfo,
// query or fragment.
func CleanURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return RedactURL(raw)
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = nil, "", "", "", false
	return u.String()
}

// Origin is u's scheme and host, the source the untrusted-data envelope
// names; "about:blank" and the like are returned whole.
func Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return CleanURL(raw)
	}
	return u.Scheme + "://" + u.Host
}

// CheckURL accepts the addresses the agent may open (ADR 0054): http and
// https URLs with a host, and about:blank.
func CheckURL(raw string) error {
	if raw == "about:blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %q is not a URL", ErrBrowserInput, RedactURL(raw))
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: only http, https and about:blank can be opened, not %q", ErrBrowserInput, RedactURL(raw))
	}
	return nil
}
