package inject

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"icaro/internal/logs"
)

// GitHub step access (ADR 0041). An image step with a github field gets a
// placeholder in GITHUB_TOKEN, GITHUB_API_URL on its egress proxy
// (GitHubAPIPath) and git configuration that sends https://github.com/
// to GitHubGitPath. The proxy relays both here, where the placeholder is
// checked against the running step attempt it was issued to, the request
// is narrowed to the step's repositories, and an installation token
// minted for exactly those repositories and permissions replaces every
// client credential. The token is filtered out of responses.

// The relay paths of the GitHub target.
const (
	GitHubAPIPath = "/github/api"
	GitHubGitPath = "/github/git"
)

// GitMaxBody caps a git request body: a push carries the whole pack.
const GitMaxBody = 2 << 30

// GitHubGrant is the step attempt a placeholder was issued to.
type GitHubGrant struct {
	ID      string
	RunID   string
	StepID  string
	Attempt int
	// Repositories are the owner/name the step may reach, as GitHub
	// spells them.
	Repositories []string
}

// GitHubUpstream is where relayed requests go: the REST API base
// (https://api.github.com or a GHES host's /api/v3), the git base
// (https://github.com or the GHES host) and the guarded transport.
type GitHubUpstream struct {
	API, Git  string
	Transport http.RoundTripper
}

// GitHubSteps is the daemon side of GitHub step access, implemented by
// githubapp.Steps.
type GitHubSteps interface {
	// AuthorizeGitHub maps a placeholder to its grant; ErrRefused when it
	// is unknown, stale, of another profile, or its attempt has ended.
	AuthorizeGitHub(ctx context.Context, profile, token string) (GitHubGrant, error)
	// GitHubToken returns an installation token for one of the grant's
	// repositories.
	GitHubToken(ctx context.Context, grant GitHubGrant, repository string) (string, error)
	// GitHubUpstream returns the upstream bases.
	GitHubUpstream(ctx context.Context) (GitHubUpstream, error)
}

func isGitHub(path string) bool {
	return path == "/github" || strings.HasPrefix(path, "/github/")
}

// githubClientToken is the placeholder a GitHub client sent: a bearer
// token (gh, Octokit, curl), "token <x>" (older clients), or the password
// of Basic auth (git, from the extraHeader or a credential helper).
func githubClientToken(h http.Header) string {
	a := strings.TrimSpace(h.Get("Authorization"))
	scheme, rest, _ := strings.Cut(a, " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(scheme) {
	case "bearer", "token":
		return rest
	case "basic":
		raw, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return ""
		}
		_, pw, ok := strings.Cut(string(raw), ":")
		if !ok {
			return ""
		}
		return pw
	}
	return ""
}

// githubTarget is one relayed request, after narrowing.
type githubTarget struct {
	git        bool
	repository string // as the grant spells it
	path       string // upstream path below the base
}

// narrowGitHub maps a relay path to its upstream path, or refuses it:
// API paths under /repos/{owner}/{repo}, and the three endpoints git
// smart HTTP uses under /{owner}/{repo}[.git]/, for the grant's
// repositories only.
func narrowGitHub(g GitHubGrant, method, path, rawQuery string) (githubTarget, error) {
	if strings.Contains(path, "//") || strings.Contains(path, "/.") || strings.ContainsAny(path, "\\%") {
		return githubTarget{}, errors.New("path is not canonical")
	}
	kind, rest, _ := strings.Cut(strings.TrimPrefix(path, "/github/"), "/")
	segs := strings.Split(rest, "/")
	switch kind {
	case "api":
		if len(segs) < 3 || segs[0] != "repos" {
			return githubTarget{}, errors.New("only /repos/{owner}/{repo} API paths are relayed")
		}
		repo, ok := grantRepo(g, segs[1], segs[2])
		if !ok {
			return githubTarget{}, fmt.Errorf("repository %s/%s is not one of this step's", segs[1], segs[2])
		}
		return githubTarget{repository: repo, path: "/" + rest}, nil
	case "git":
		if len(segs) < 3 {
			return githubTarget{}, errors.New("not a git smart HTTP path")
		}
		name := strings.TrimSuffix(segs[1], ".git")
		repo, ok := grantRepo(g, segs[0], name)
		if !ok {
			return githubTarget{}, fmt.Errorf("repository %s/%s is not one of this step's", segs[0], name)
		}
		endpoint := strings.Join(segs[2:], "/")
		q, _ := url.ParseQuery(rawQuery)
		switch {
		case endpoint == "info/refs" && (method == http.MethodGet || method == http.MethodHead) &&
			(q.Get("service") == "git-upload-pack" || q.Get("service") == "git-receive-pack"):
		case (endpoint == "git-upload-pack" || endpoint == "git-receive-pack") && method == http.MethodPost:
		default:
			return githubTarget{}, fmt.Errorf("%s /%s is not a git smart HTTP request", method, endpoint)
		}
		return githubTarget{git: true, repository: repo, path: "/" + repo + ".git/" + endpoint}, nil
	}
	return githubTarget{}, errors.New("unknown GitHub relay path")
}

// grantRepo finds owner/name among the grant's repositories; GitHub
// names are case-insensitive.
func grantRepo(g GitHubGrant, owner, name string) (string, bool) {
	if owner == "" || name == "" {
		return "", false
	}
	for _, r := range g.Repositories {
		if strings.EqualFold(r, owner+"/"+name) {
			return r, true
		}
	}
	return "", false
}

func (h *Handler) serveGitHub(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	ent := Entry{Profile: h.Profile, Provider: "github", Method: r.Method, Path: r.URL.Path}
	isGit := strings.HasPrefix(r.URL.Path, GitHubGitPath+"/")
	refuse := func(status int, msg string) {
		if status == http.StatusUnauthorized && isGit {
			w.Header().Set("WWW-Authenticate", `Basic realm="icaro"`)
		}
		writeError(w, status, msg)
	}
	if h.GitHub == nil {
		refuse(http.StatusNotFound, "GitHub step access is not enabled in this daemon")
		return
	}
	grant, err := h.GitHub.AuthorizeGitHub(r.Context(), h.Profile, githubClientToken(r.Header))
	if err != nil {
		if errors.Is(err, ErrRefused) {
			// The reason is not logged: it is derived from the client's token.
			// The grants side logs what it knows without it.
			h.log().Warn("github relay refused: bad or stale step token", "profile", h.Profile, "path", r.URL.Path)
			refuse(http.StatusUnauthorized, "this step's GitHub token is not valid (has the step ended?)")
			return
		}
		h.log().Error("github relay: cannot authorize the step's token", "profile", h.Profile)
		refuse(http.StatusServiceUnavailable, "cannot check the step's GitHub token now")
		return
	}
	ent.Session, ent.Run, ent.Step, ent.Attempt = grant.RunID, grant.RunID, grant.StepID, grant.Attempt
	var token string
	defer func() {
		ent.DurationMS = time.Since(start).Milliseconds()
		if ent.Error != "" {
			ent.Error = logs.RedactString(ent.Error, []string{token})
		}
		if h.Audit != nil {
			h.Audit.Record(ent)
		}
	}()
	if r.URL.RawPath != "" {
		ent.Status, ent.Error = http.StatusForbidden, "path not allowed"
		refuse(http.StatusForbidden, "encoded paths are not relayed")
		return
	}
	tgt, err := narrowGitHub(grant, r.Method, r.URL.Path, r.URL.RawQuery)
	if err != nil {
		ent.Status, ent.Error = http.StatusForbidden, err.Error()
		refuse(http.StatusForbidden, err.Error())
		return
	}
	maxBody := h.MaxBody
	if maxBody <= 0 {
		maxBody = DefaultMaxBody
	}
	if tgt.git {
		maxBody = GitMaxBody
	}
	if r.ContentLength > maxBody {
		ent.Status, ent.Error = http.StatusRequestEntityTooLarge, "request body too large"
		refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("request body over %d bytes", maxBody))
		return
	}
	up, err := h.GitHub.GitHubUpstream(r.Context())
	if err != nil {
		ent.Status, ent.Error = http.StatusBadGateway, "upstream: "+err.Error()
		refuse(http.StatusBadGateway, "GitHub is not configured: "+err.Error())
		return
	}
	base := up.API
	if tgt.git {
		base = up.Git
	}
	bu, err := url.Parse(base)
	if err != nil || bu.Scheme != "https" || bu.Host == "" {
		ent.Status, ent.Error = http.StatusBadGateway, "upstream is not an https URL"
		refuse(http.StatusBadGateway, "upstream is not an https URL")
		return
	}
	token, err = h.GitHub.GitHubToken(r.Context(), grant, tgt.repository)
	if err != nil || token == "" {
		ent.Status, ent.Error = http.StatusBadGateway, fmt.Sprintf("installation token: %v", err)
		h.log().Warn("github relay: installation token", "run", grant.RunID, "step", grant.StepID, "repository", tgt.repository, "err", logs.RedactString(fmt.Sprint(err), nil))
		refuse(http.StatusBadGateway, fmt.Sprintf("no installation token for %s: %s", tgt.repository, logs.RedactString(fmt.Sprint(err), nil)))
		return
	}
	body := &countingReader{r: r.Body, max: maxBody}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, (&url.URL{
		Scheme: bu.Scheme, Host: bu.Host, Path: strings.TrimSuffix(bu.Path, "/") + tgt.path, RawQuery: r.URL.RawQuery,
	}).String(), body)
	if err != nil {
		ent.Status, ent.Error = http.StatusBadRequest, err.Error()
		refuse(http.StatusBadRequest, "bad request")
		return
	}
	if r.ContentLength == 0 {
		out.Body = http.NoBody
	}
	out.ContentLength = r.ContentLength // -1 streams a chunked push as it comes
	out.Header = r.Header.Clone()
	dropHeaders(out.Header, requestHeaderDrop)
	if tgt.git {
		out.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
	} else {
		out.Header.Set("Authorization", "Bearer "+token)
	}
	rt := up.Transport
	if rt == nil {
		rt = h.transport()
	}
	resp, err := rt.RoundTrip(out)
	ent.RequestBytes = body.n.Load()
	if err != nil {
		if body.over.Load() {
			ent.Status, ent.Error = http.StatusRequestEntityTooLarge, "request body too large"
			refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("request body over %d bytes", maxBody))
			return
		}
		ent.Status, ent.Error = http.StatusBadGateway, "upstream: "+err.Error()
		h.log().Warn("github relay: upstream failed", "run", grant.RunID, "step", grant.StepID, "err", logs.RedactString(err.Error(), []string{token}))
		refuse(http.StatusBadGateway, "GitHub unreachable")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	dropHeaders(resp.Header, responseHeaderDrop)
	for k, vs := range resp.Header {
		for _, v := range vs {
			if strings.Contains(v, token) {
				continue
			}
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	ent.Status = resp.StatusCode
	n, err := stream(w, resp.Body, token)
	ent.ResponseBytes = n
	if err != nil {
		ent.Error = "stream: " + err.Error()
	}
}
