// Package githubapp is the daemon's GitHub App credential provider
// (ADR 0041). It signs short-lived JWTs with the App's private key, finds
// the installation for a repository, and mints installation tokens for one
// repository and an action's declared permissions. Manifests only name the
// github-app auth kind; everything that needs a key happens here.
//
// The private key is read from the secret store for each JWT, through the
// credential's host binding, and is never logged or kept in memory. Minted
// tokens live only in an in-memory cache owned by one goroutine.
package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"icaro/internal/integration"
	"icaro/internal/logs"
)

// Credentials is the slice of the secret store the provider reads; it
// enforces each credential's host binding.
type Credentials interface {
	ResolveFor(ctx context.Context, name, host string) (string, error)
}

// Options configure a Provider.
type Options struct {
	Secrets Credentials
	Log     *slog.Logger
	// Now is the clock (tests).
	Now func() time.Time
	// InstallTTL is how long a looked-up installation id is reused
	// (default one hour).
	InstallTTL time.Duration
	// Prune is how often expired entries are dropped (default ten
	// minutes).
	Prune time.Duration
}

// Timing rules from GitHub: a JWT may live at most ten minutes, and the
// provider backdates it a minute for clock skew. A token is reused until
// five minutes before it expires.
const (
	jwtBackdate  = 60 * time.Second
	jwtLife      = 10 * time.Minute
	refreshAhead = 5 * time.Minute
	maxResponse  = 1 << 20
)

// Provider mints and caches installation tokens. Its cache is owned by
// the goroutine in Run; callers reach it over a channel (no mutexes).
type Provider struct {
	o    Options
	reqs chan func(*state)
}

type state struct {
	tokens   map[string]cachedToken
	installs map[string]cachedInstall
	// lastErr is the last failed Token per API host, cleared by the next
	// success, for `icaro integration status` (redacted).
	lastErr map[string]TokenError
}

// TokenError is the last token failure on a host.
type TokenError struct {
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

type cachedToken struct {
	token   string
	expires time.Time
}

type cachedInstall struct {
	id      int64
	expires time.Time
}

var _ integration.AppTokens = (*Provider)(nil)

// New returns a provider; Run must be running for Token to answer.
func New(o Options) *Provider {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.InstallTTL <= 0 {
		o.InstallTTL = time.Hour
	}
	if o.Prune <= 0 {
		o.Prune = 10 * time.Minute
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Provider{o: o, reqs: make(chan func(*state))}
}

// Name implements the app component interface.
func (p *Provider) Name() string { return "github-app" }

// Run owns the cache until ctx ends.
func (p *Provider) Run(ctx context.Context) error {
	st := &state{tokens: map[string]cachedToken{}, installs: map[string]cachedInstall{}, lastErr: map[string]TokenError{}}
	t := time.NewTicker(p.o.Prune)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case f := <-p.reqs:
			f(st)
		case <-t.C:
			now := p.o.Now()
			for k, c := range st.tokens {
				if !now.Before(c.expires) {
					delete(st.tokens, k)
				}
			}
			for k, c := range st.installs {
				if !now.Before(c.expires) {
					delete(st.installs, k)
				}
			}
		}
	}
}

// do runs f on the cache's goroutine.
func (p *Provider) do(ctx context.Context, f func(*state)) error {
	done := make(chan struct{})
	select {
	case p.reqs <- func(s *state) { f(s); close(done) }:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Token returns an installation token for r's repository and permissions:
// from the cache while it has more than five minutes left, else freshly
// minted. A trigger's installation id is tried first; if GitHub does not
// know it for this repository, the installation is looked up instead.
func (p *Provider) Token(ctx context.Context, r integration.AppTokenRequest) (string, error) {
	tok, err := p.token(ctx, r)
	host, at := strings.ToLower(r.Host), p.o.Now()
	_ = p.do(ctx, func(s *state) {
		if err != nil {
			s.lastErr[host] = TokenError{Error: logs.RedactString(err.Error(), nil), At: at}
		} else {
			delete(s.lastErr, host)
		}
	})
	return tok, err
}

// ReadToken is Token without recording a failure as the host's last
// error: the repository cache asks for every GitHub repository it
// fetches, and one the App is not installed on is no fault of the App.
func (p *Provider) ReadToken(ctx context.Context, r integration.AppTokenRequest) (string, error) {
	return p.token(ctx, r)
}

// LastError returns the last token failure on host, if the last attempt
// failed.
func (p *Provider) LastError(ctx context.Context, host string) (TokenError, bool) {
	var e TokenError
	var ok bool
	_ = p.do(ctx, func(s *state) { e, ok = s.lastErr[strings.ToLower(host)] })
	return e, ok
}

func (p *Provider) token(ctx context.Context, r integration.AppTokenRequest) (string, error) {
	if err := checkRequest(r); err != nil {
		return "", err
	}
	inst, fromTrigger := r.Installation, r.Installation > 0
	if !fromTrigger {
		id, err := p.installation(ctx, r)
		if err != nil {
			return "", err
		}
		inst = id
	}
	if tok := p.cached(ctx, tokenKey(r, inst)); tok != "" {
		return tok, nil
	}
	tok, exp, status, err := p.mint(ctx, r, inst)
	if err != nil && fromTrigger && (status == http.StatusNotFound || status == http.StatusUnprocessableEntity) {
		id, lerr := p.installation(ctx, r)
		if lerr != nil {
			return "", lerr
		}
		inst = id
		if tok := p.cached(ctx, tokenKey(r, inst)); tok != "" {
			return tok, nil
		}
		tok, exp, _, err = p.mint(ctx, r, inst)
	}
	if err != nil {
		return "", err
	}
	key := tokenKey(r, inst)
	if err := p.do(ctx, func(s *state) { s.tokens[key] = cachedToken{token: tok, expires: exp} }); err != nil {
		return "", err
	}
	return tok, nil
}

// Mint returns a fresh token for r and when it expires, without the
// cache: a workflow step's token (ADR 0041) is revoked when the step ends,
// so it must never be handed to an action as well. The installation is
// found as for Token.
func (p *Provider) Mint(ctx context.Context, r integration.AppTokenRequest) (string, time.Time, error) {
	if err := checkRequest(r); err != nil {
		return "", time.Time{}, err
	}
	inst, fromTrigger := r.Installation, r.Installation > 0
	if !fromTrigger {
		id, err := p.installation(ctx, r)
		if err != nil {
			return "", time.Time{}, err
		}
		inst = id
	}
	tok, exp, status, err := p.mint(ctx, r, inst)
	if err != nil && fromTrigger && (status == http.StatusNotFound || status == http.StatusUnprocessableEntity) {
		id, lerr := p.installation(ctx, r)
		if lerr != nil {
			return "", time.Time{}, lerr
		}
		tok, exp, _, err = p.mint(ctx, r, id)
	}
	if err != nil {
		return "", time.Time{}, err
	}
	return tok, exp, nil
}

// Forget drops every cached token for r's host, repository and
// permissions, whatever installation minted it.
func (p *Provider) Forget(ctx context.Context, r integration.AppTokenRequest) {
	suffix := "|" + strings.ToLower(r.Repository) + "|" + permKey(r.Permissions)
	prefix := strings.ToLower(r.Host) + "|"
	_ = p.do(ctx, func(s *state) {
		for k := range s.tokens {
			if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, suffix) {
				delete(s.tokens, k)
			}
		}
	})
}

// Revoke ends token on GitHub before it expires, and drops it from the
// cache.
func (p *Provider) Revoke(ctx context.Context, r integration.AppTokenRequest, token string) error {
	if err := checkRequest(r); err != nil {
		return err
	}
	_ = p.do(ctx, func(s *state) {
		for k, c := range s.tokens {
			if c.token == token {
				delete(s.tokens, k)
			}
		}
	})
	status, _, err := p.call(ctx, r, http.MethodDelete, "/installation/token", token, nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusUnauthorized {
		return fmt.Errorf("revoke installation token: HTTP %d", status)
	}
	return nil
}

func (p *Provider) cached(ctx context.Context, key string) string {
	var tok string
	now := p.o.Now()
	_ = p.do(ctx, func(s *state) {
		c, ok := s.tokens[key]
		if ok && now.Before(c.expires.Add(-refreshAhead)) {
			tok = c.token
		}
	})
	return tok
}

// installation finds the App's installation on r's repository, cached for
// InstallTTL; a 404 drops the cached id.
func (p *Provider) installation(ctx context.Context, r integration.AppTokenRequest) (int64, error) {
	key := strings.ToLower(r.Host) + "|" + strings.ToLower(r.Repository)
	now := p.o.Now()
	var id int64
	if err := p.do(ctx, func(s *state) {
		if c, ok := s.installs[key]; ok && now.Before(c.expires) {
			id = c.id
		}
	}); err != nil {
		return 0, err
	}
	if id > 0 {
		return id, nil
	}
	jwt, err := p.jwt(ctx, r)
	if err != nil {
		return 0, err
	}
	status, body, err := p.call(ctx, r, http.MethodGet, "/repos/"+r.Repository+"/installation", jwt, nil)
	if err != nil {
		return 0, err
	}
	if status == http.StatusNotFound {
		_ = p.do(ctx, func(s *state) { delete(s.installs, key) })
		return 0, fmt.Errorf("the GitHub App is not installed on %s", r.Repository)
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("find the App's installation on %s: HTTP %d: %s", r.Repository, status, snippet(body))
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID <= 0 {
		return 0, fmt.Errorf("find the App's installation on %s: unexpected response", r.Repository)
	}
	exp := p.o.Now().Add(p.o.InstallTTL)
	if err := p.do(ctx, func(s *state) { s.installs[key] = cachedInstall{id: out.ID, expires: exp} }); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// mint asks GitHub for a token for exactly r's repository and permissions.
func (p *Provider) mint(ctx context.Context, r integration.AppTokenRequest, inst int64) (string, time.Time, int, error) {
	jwt, err := p.jwt(ctx, r)
	if err != nil {
		return "", time.Time{}, 0, err
	}
	_, name, _ := strings.Cut(r.Repository, "/")
	req := map[string]any{"repositories": []string{name}, "permissions": r.Permissions}
	status, body, err := p.call(ctx, r, http.MethodPost, "/app/installations/"+strconv.FormatInt(inst, 10)+"/access_tokens", jwt, req)
	if err != nil {
		return "", time.Time{}, 0, err
	}
	if status != http.StatusCreated {
		return "", time.Time{}, status, fmt.Errorf("mint an installation token for %s: HTTP %d: %s", r.Repository, status, snippet(body))
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Token == "" {
		return "", time.Time{}, status, fmt.Errorf("mint an installation token for %s: unexpected response", r.Repository)
	}
	if out.ExpiresAt.IsZero() {
		out.ExpiresAt = p.o.Now().Add(time.Hour)
	}
	p.o.Log.Debug("github app token minted", "repository", r.Repository, "installation", inst, "expires", out.ExpiresAt)
	return out.Token, out.ExpiresAt, status, nil
}

// jwt signs an App JWT. The key and id are read for this call only,
// through their binding to r.Host.
func (p *Provider) jwt(ctx context.Context, r integration.AppTokenRequest) (string, error) {
	if p.o.Secrets == nil {
		return "", errors.New("no secret store configured")
	}
	idName := r.Integration + "." + integration.CredAppID
	keyName := r.Integration + "." + integration.CredAppPrivateKey
	appID, err := p.o.Secrets.ResolveFor(ctx, idName, r.Host)
	if err != nil {
		return "", fmt.Errorf("credential %s: %w", idName, err)
	}
	pemKey, err := p.o.Secrets.ResolveFor(ctx, keyName, r.Host)
	if err != nil {
		return "", fmt.Errorf("credential %s: %w", keyName, err)
	}
	key, err := ParsePrivateKey(pemKey)
	if err != nil {
		return "", fmt.Errorf("credential %s: %w", keyName, err)
	}
	return SignJWT(strings.TrimSpace(appID), key, p.o.Now())
}

// call sends one API request to r.APIBase with bearer auth.
func (p *Provider) call(ctx context.Context, r integration.AppTokenRequest, method, path, bearer string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(r.APIBase, "/")+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "icaro")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		// The transport's error names the URL, never a header.
		return 0, nil, fmt.Errorf("github app request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return 0, nil, fmt.Errorf("read github app response: %w", err)
	}
	return resp.StatusCode, raw, nil
}

// checkRequest refuses a request the provider must not serve: no client,
// a malformed repository, or an API base on another host than the one the
// credentials are resolved for.
func checkRequest(r integration.AppTokenRequest) error {
	if r.Client == nil {
		return errors.New("github app: no HTTP client")
	}
	if r.Integration == "" || r.Host == "" {
		return errors.New("github app: no integration or host")
	}
	if !integration.ValidRepo(r.Repository) {
		return fmt.Errorf("github app: repository %q is not owner/name", r.Repository)
	}
	u, err := url.Parse(r.APIBase)
	if err != nil || u.Scheme == "" || !strings.EqualFold(u.Hostname(), r.Host) {
		return fmt.Errorf("github app: API base %q is not on %s", r.APIBase, r.Host)
	}
	return nil
}

// tokenKey identifies a token by host, installation, repository and
// permissions.
func tokenKey(r integration.AppTokenRequest, inst int64) string {
	return strings.ToLower(r.Host) + "|" + strconv.FormatInt(inst, 10) + "|" + strings.ToLower(r.Repository) + "|" + permKey(r.Permissions)
}

func permKey(perms map[string]string) string {
	keys := make([]string, 0, len(perms))
	for k := range perms {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + perms[k]
	}
	return strings.Join(parts, ",")
}

// snippet is the start of a response body, with token formats redacted.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return logs.RedactString(s, nil)
}

// ParsePrivateKey reads an App private key: PEM, PKCS#1 (what GitHub
// issues) or PKCS#8, RSA.
func ParsePrivateKey(s string) (*rsa.PrivateKey, error) { return integration.ParseAppPrivateKey(s) }

// SignJWT returns an RS256 App JWT issued by appID, backdated a minute and
// valid until ten minutes after its issue time.
func SignJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	if appID == "" {
		return "", errors.New("empty app id")
	}
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	iat := now.Add(-jwtBackdate)
	claims, err := json.Marshal(map[string]any{"iat": iat.Unix(), "exp": iat.Add(jwtLife).Unix(), "iss": appID})
	if err != nil {
		return "", err
	}
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}
