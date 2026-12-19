package integration

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"icaro/internal/expr"
	"icaro/internal/secrets"
	"icaro/internal/workflow"
)

// AppTokens mints GitHub App installation tokens (ADR 0041). The daemon's
// githubapp provider implements it; manifests only name the auth kind.
type AppTokens interface {
	// Token returns an installation token for r, minted or cached.
	Token(ctx context.Context, r AppTokenRequest) (string, error)
	// Forget drops a cached token for r, after the provider refused it.
	Forget(ctx context.Context, r AppTokenRequest)
}

// AppTokenRequest asks for a token for one repository with the action's
// declared permissions.
type AppTokenRequest struct {
	// Integration owns the app_id and app_private_key credentials.
	Integration string
	// Host is the API host; the credentials must be bound to it, and the
	// provider calls no other.
	Host string
	// APIBase is the REST API base URL on Host (https://api.github.com, or
	// a GitHub Enterprise Server's https://<host>/api/v3).
	APIBase string
	// Installation is the delivery's trigger.installation_id, 0 when the
	// provider must look it up.
	Installation int64
	Repository   string
	Permissions  map[string]string
	// Client is the executor's guarded HTTP client (SSRF guard, no
	// redirects).
	Client *http.Client `json:"-"`
}

// authResult is the credential an action call carries.
type authResult struct {
	headerName, header string
	param, query       string
	secrets            []string
	// app is set when a GitHub App token was attached, for the re-mint
	// after a 401.
	app *AppTokenRequest
}

// authorize picks the first of the action's auths whose credentials are
// configured and renders what it attaches. A credential that exists but is
// not bound to host is an error, never a reason to fall back.
func (e *Executor) authorize(ctx context.Context, integ string, m *Manifest, act Action, env expr.Env, u *url.URL, host string, client *http.Client) (authResult, error) {
	var res authResult
	var missing []string
	for _, name := range act.Request.Auth {
		a := m.Auth[name]
		switch a.Kind {
		case AuthNone:
			return res, nil
		case AuthGitHubApp:
			ok, err := e.configured(ctx, integ+"."+CredAppID, host)
			if err != nil {
				return res, err
			}
			if !ok {
				missing = append(missing, fmt.Sprintf("%s.%s and %s.%s", integ, CredAppID, integ, CredAppPrivateKey))
				continue
			}
			return e.appAuth(ctx, integ, act, env, u, host, client)
		}
		cred := integ + "." + a.Credential
		if e.Secrets == nil {
			return res, errors.New("no secret store configured")
		}
		val, err := e.Secrets.ResolveFor(ctx, cred, host)
		if errors.Is(err, secrets.ErrNotFound) && len(act.Request.Auth) > 1 {
			missing = append(missing, cred)
			continue
		}
		if err != nil {
			return res, fmt.Errorf("credential %s: %w (add it with `icaro credential add %s %s`)", cred, err, integ, a.Credential)
		}
		res.secrets = append(res.secrets, val)
		switch a.Kind {
		case AuthBearer:
			res.headerName, res.header = "Authorization", "Bearer "+val
		case AuthHeader:
			res.headerName, res.header = a.Header, a.Prefix+val
		case AuthQuery:
			res.param, res.query = a.Param, val
		case AuthBasic:
			userpass := val
			if a.Username != "" {
				user, err := expr.RenderString(a.Username, env)
				if err != nil {
					return res, err
				}
				userpass = user + ":" + val
			}
			enc := base64.StdEncoding.EncodeToString([]byte(userpass))
			res.headerName, res.header = "Authorization", "Basic "+enc
			res.secrets = append(res.secrets, enc)
		}
		return res, nil
	}
	if len(missing) > 0 {
		return res, fmt.Errorf("no credentials for %s: add %s (`icaro credential add`)", strings.Join(act.Request.Auth, " or "), strings.Join(missing, ", or "))
	}
	return res, nil
}

// configured reports whether credential name exists and may be sent to
// host.
func (e *Executor) configured(ctx context.Context, name, host string) (bool, error) {
	if e.Secrets == nil {
		return false, errors.New("no secret store configured")
	}
	_, err := e.Secrets.ResolveFor(ctx, name, host)
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("credential %s: %w", name, err)
	}
	return true, nil
}

// appAuth mints (or reuses) an installation token for the action's
// repository and permissions.
func (e *Executor) appAuth(ctx context.Context, integ string, act Action, env expr.Env, u *url.URL, host string, client *http.Client) (authResult, error) {
	if e.Apps == nil {
		return authResult{}, errors.New("github app auth is not available in this daemon")
	}
	repo, err := expr.RenderString(act.App.Repository, env)
	if err != nil {
		return authResult{}, fmt.Errorf("render app repository: %w", err)
	}
	if !ValidRepo(repo) {
		return authResult{}, fmt.Errorf("app repository %q is not owner/name", repo)
	}
	r := AppTokenRequest{
		Integration: integ, Host: host, APIBase: apiBase(env, u, host),
		Installation: installationOf(workflow.TriggerOf(ctx)), Repository: repo,
		Permissions: act.App.Permissions, Client: client,
	}
	tok, err := e.Apps.Token(ctx, r)
	if err != nil {
		return authResult{}, fmt.Errorf("github app token: %w", err)
	}
	return authResult{headerName: "Authorization", header: "Bearer " + tok, secrets: []string{tok}, app: &r}, nil
}

// apiBase is the configured base URL when it is on the request's host,
// else the host's root.
func apiBase(env expr.Env, u *url.URL, host string) string {
	cfg, _ := env["config"].(map[string]any)
	if b, _ := cfg["base_url"].(string); b != "" {
		if bu, err := url.Parse(b); err == nil && strings.EqualFold(bu.Hostname(), host) && bu.Scheme == u.Scheme {
			return strings.TrimRight(b, "/")
		}
	}
	return u.Scheme + "://" + u.Host
}

// installationOf reads trigger.installation_id, as a number or a string.
func installationOf(trigger map[string]any) int64 {
	var id int64
	switch v := trigger["installation_id"].(type) {
	case float64:
		id = int64(v)
	case int64:
		id = v
	case int:
		id = int64(v)
	case string:
		id, _ = strconv.ParseInt(v, 10, 64)
	}
	if id < 0 {
		return 0
	}
	return id
}

// ValidRepo accepts owner/name with GitHub's characters.
func ValidRepo(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && repoPart(owner) && repoPart(name) && name != "." && name != ".." && owner != "." && owner != ".."
}

func repoPart(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

// ParseAppPrivateKey reads a GitHub App private key: PEM, PKCS#1 (what
// GitHub issues) or PKCS#8, RSA.
func ParseAppPrivateKey(s string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(s)))
	if block == nil {
		return nil, errors.New("not a PEM private key")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("not an RSA private key")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an RSA private key")
	}
	return rk, nil
}

// checkAppCredential refuses a GitHub App credential that cannot work: an
// app id that is not a number, or a private key that is not an RSA PEM.
// It never quotes the value.
func checkAppCredential(cred, value string) error {
	switch cred {
	case CredAppID:
		if _, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err != nil {
			return invalid("%s must be the App's numeric id", cred)
		}
	case CredAppPrivateKey:
		if _, err := ParseAppPrivateKey(value); err != nil {
			return invalid("%s: %v (give the .pem file GitHub generated for the App)", cred, err)
		}
	}
	return nil
}
