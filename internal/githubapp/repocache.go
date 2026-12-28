package githubapp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"icaro/internal/integration"
)

// TokenSource mints the repository cache's read tokens: the Provider's
// cached installation tokens (ReadToken).
type TokenSource interface {
	ReadToken(ctx context.Context, r integration.AppTokenRequest) (string, error)
}

// RepoAuth authorizes the repository cache's fetches of GitHub
// repositories with a contents: read installation token (ADR 0041). The
// token stays on the host: the session package hands git the header in
// the fetch's environment only.
type RepoAuth struct {
	Tokens      TokenSource
	Targets     Targets
	Integration string // default "github"
}

// errNotGitHub marks a source this authorizer does not cover.
var errNotGitHub = errors.New("not a repository of the GitHub App's host")

var repoPath = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?/?$`)

// FetchHeader returns the Authorization header for a fetch of source, ""
// for a source that is not an https repository URL on the App's web host
// (a local path, ssh, another host), and an error when the App cannot
// read the repository.
func (a *RepoAuth) FetchHeader(ctx context.Context, source string) (string, error) {
	integ := a.Integration
	if integ == "" {
		integ = "github"
	}
	t, err := a.Targets.AppTarget(integ)
	if err != nil {
		return "", nil // no GitHub integration: nothing to authorize
	}
	repo, err := githubRepo(source, t.WebBase)
	if errors.Is(err, errNotGitHub) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	host := t.Host
	if u, err := url.Parse(t.APIBase); err == nil && u.Hostname() != "" {
		host = strings.ToLower(u.Hostname())
	}
	tok, err := a.Tokens.ReadToken(ctx, integration.AppTokenRequest{
		Integration: integ, Host: host, APIBase: t.APIBase, Repository: repo,
		Permissions: map[string]string{"contents": "read", "metadata": "read"}, Client: t.Client,
	})
	if err != nil {
		return "", fmt.Errorf("read token for %s: %w", repo, err)
	}
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok)), nil
}

// githubRepo returns owner/name for an https URL of a repository on web's
// host, errNotGitHub for any other source.
func githubRepo(source, web string) (string, error) {
	w, err := url.Parse(web)
	if err != nil || w.Hostname() == "" {
		return "", errNotGitHub
	}
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, w.Host) {
		return "", errNotGitHub
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return "", fmt.Errorf("%s: a GitHub repository URL has no credentials, query or escapes", u.Redacted())
	}
	path := strings.TrimPrefix(u.Path, strings.TrimSuffix(w.Path, "/"))
	m := repoPath.FindStringSubmatch(path)
	if m == nil || strings.HasPrefix(m[2], ".") {
		return "", fmt.Errorf("%s is not a repository URL (https://%s/owner/name)", u.Redacted(), w.Host)
	}
	return m[1] + "/" + m[2], nil
}
