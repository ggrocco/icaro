// Package oidc is the relying-party side of OpenID Connect sign-in (ADR
// 0063): discovery, the authorization code flow with PKCE, and ID token
// verification. It is written on the standard library and keeps no state
// between calls: each sign-in reads the provider's metadata and keys
// afresh, so nothing here needs a lock or a cache.
package oidc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// maxBody caps every answer read from a provider.
const maxBody = 1 << 20

// Skew is the clock difference tolerated on exp, iat and nbf.
const Skew = time.Minute

// DefaultScopes are asked for when a provider names none.
var DefaultScopes = []string{"openid", "email", "profile"}

// MFAMethods are the amr values (RFC 8176) that count as multi-factor by
// default: "mfa", and hardware- or software-bound proof-of-possession keys.
var MFAMethods = []string{"mfa", "hwk", "swk"}

// Provider is an OpenID provider and this daemon's client registration
// with it.
type Provider struct {
	// Issuer is the provider's issuer URL, exactly as its ID tokens name
	// it (Okta: https://<org>.okta.com or .../oauth2/<server>).
	Issuer       string
	ClientID     string
	ClientSecret string // empty for a public client, which PKCE protects
	RedirectURL  string
	Scopes       []string
	// HTTP does the requests; nil is a client with a 15-second timeout.
	HTTP *http.Client
}

// Metadata is the part of a provider's discovery document this package uses.
type Metadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
}

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// CheckURL accepts https URLs, and http only on a loopback host (a
// provider run on this machine, as in development).
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return invalid("%q is not an absolute URL", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return invalid("%q must be https", raw)
}

// Discover reads the provider's discovery document and checks it names
// this issuer and safe endpoints.
func (p *Provider) Discover(ctx context.Context) (*Metadata, error) {
	var m Metadata
	if err := p.getJSON(ctx, strings.TrimSuffix(p.Issuer, "/")+"/.well-known/openid-configuration", &m); err != nil {
		return nil, err
	}
	if m.Issuer != p.Issuer {
		return nil, invalid("discovery names issuer %q, not %q", m.Issuer, p.Issuer)
	}
	for _, u := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.JWKSURI} {
		if err := CheckURL(u); err != nil {
			return nil, invalid("discovery endpoint: %v", err)
		}
	}
	if len(m.CodeChallengeMethods) > 0 && !slices.Contains(m.CodeChallengeMethods, "S256") {
		return nil, invalid("the provider does not support PKCE S256")
	}
	return &m, nil
}

// Keys reads the provider's signing keys.
func (p *Provider) Keys(ctx context.Context, m *Metadata) (*JWKS, error) {
	var s JWKS
	if err := p.getJSON(ctx, m.JWKSURI, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (p *Provider) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	res, err := p.client().Do(req)
	if err != nil {
		return fmt.Errorf("oidc: %s: %w", u, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return fmt.Errorf("oidc: %s: %w", u, err)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc: %s: %s", u, res.Status)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return invalid("%s: %v", u, err)
	}
	return nil
}

// Challenge is the S256 PKCE challenge of a verifier (RFC 7636).
func Challenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// AuthURL is where the browser goes to sign in.
func (p *Provider) AuthURL(m *Metadata, state, nonce, verifier string) string {
	scopes := p.Scopes
	if len(scopes) == 0 {
		scopes = DefaultScopes
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {p.ClientID},
		"redirect_uri":          {p.RedirectURL},
		"scope":                 {strings.Join(scopes, " ")},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {Challenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	sep := "?"
	if strings.Contains(m.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	return m.AuthorizationEndpoint + sep + q.Encode()
}

// Exchange trades an authorization code for the raw ID token.
func (p *Provider) Exchange(ctx context.Context, m *Metadata, code, verifier string) (string, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.RedirectURL},
		"code_verifier": {verifier},
	}
	if p.ClientSecret == "" {
		form.Set("client_id", p.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if p.ClientSecret != "" {
		// client_secret_basic: both parts form-encoded (RFC 6749 2.3.1).
		req.SetBasicAuth(url.QueryEscape(p.ClientID), url.QueryEscape(p.ClientSecret))
	}
	res, err := p.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("oidc: token endpoint: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return "", fmt.Errorf("oidc: token endpoint: %w", err)
	}
	var tr struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	_ = json.Unmarshal(b, &tr)
	if res.StatusCode != http.StatusOK || tr.Error != "" {
		return "", invalid("token endpoint: %s %s %s", res.Status, tr.Error, tr.Desc)
	}
	if tr.IDToken == "" {
		return "", invalid("token endpoint returned no id_token")
	}
	return tr.IDToken, nil
}

// Claims are the ID token claims a sign-in uses.
type Claims struct {
	Issuer        string   `json:"iss"`
	Subject       string   `json:"sub"`
	Audience      audience `json:"aud"`
	AZP           string   `json:"azp"`
	Expiry        int64    `json:"exp"`
	IssuedAt      int64    `json:"iat"`
	NotBefore     int64    `json:"nbf"`
	Nonce         string   `json:"nonce"`
	Email         string   `json:"email"`
	EmailVerified flexBool `json:"email_verified"`
	Name          string   `json:"name"`
	AMR           []string `json:"amr"`
}

// MFA reports whether the token says the provider used one of methods.
func (c *Claims) MFA(methods []string) bool {
	for _, a := range c.AMR {
		if slices.Contains(methods, a) {
			return true
		}
	}
	return false
}

// audience is "aud": a string or an array of them.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*a = audience{s}
		return nil
	}
	var l []string
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	*a = l
	return nil
}

// flexBool is a boolean some providers send as a string.
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "true", `"true"`:
		*f = true
	default:
		*f = false
	}
	return nil
}

// VerifyIDToken checks an ID token's signature against the key set and
// its claims against this provider, the nonce of this sign-in and now
// (OpenID Connect Core 3.1.3.7).
func (p *Provider) VerifyIDToken(raw string, keys *JWKS, nonce string, now time.Time) (*Claims, error) {
	t, err := ParseJWT(raw)
	if err != nil {
		return nil, err
	}
	if err := t.Verify(keys); err != nil {
		return nil, err
	}
	var c Claims
	if err := json.Unmarshal(t.Payload, &c); err != nil {
		return nil, invalid("claims: %v", err)
	}
	switch {
	case c.Issuer != p.Issuer:
		return nil, invalid("issuer %q is not %q", c.Issuer, p.Issuer)
	case !slices.Contains(c.Audience, p.ClientID):
		return nil, invalid("the token is not for this client")
	case len(c.Audience) > 1 && c.AZP != p.ClientID:
		return nil, invalid("azp %q is not this client", c.AZP)
	case c.AZP != "" && c.AZP != p.ClientID:
		return nil, invalid("azp %q is not this client", c.AZP)
	case c.Subject == "" || len(c.Subject) > 255:
		return nil, invalid("bad subject")
	case c.Expiry == 0 || now.After(time.Unix(c.Expiry, 0).Add(Skew)):
		return nil, invalid("the token expired")
	case c.IssuedAt == 0 || time.Unix(c.IssuedAt, 0).After(now.Add(Skew)):
		return nil, invalid("the token is issued in the future")
	case c.NotBefore != 0 && time.Unix(c.NotBefore, 0).After(now.Add(Skew)):
		return nil, invalid("the token is not valid yet")
	case nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1:
		return nil, invalid("the nonce does not match this sign-in")
	}
	return &c, nil
}
