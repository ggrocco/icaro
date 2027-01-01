package githubapp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/inject"
	"icaro/internal/integration"
	"icaro/internal/store"
)

// GitHub step access (ADR 0041). Each attempt of an image or agent step
// with a github field gets a grant: a capability token (the placeholder its
// container holds), the repositories it may reach and the permissions its
// installation tokens are minted with. The relay authorizes requests with
// the placeholder, and asks here for a token per repository; tokens are
// minted on first use, never cached with actions' tokens, sealed with the
// daemon's master key in the store, and revoked when the attempt ends, or
// by the sweep after a crash.

// grantPrefix starts a step's placeholder, after inject.TokenPrefix.
const grantPrefix = inject.TokenPrefix + "gh-"

// StepStore is the slice of the store the grants use.
type StepStore interface {
	PutStepGitHubGrant(ctx context.Context, g *store.StepGitHubGrant) error
	GetStepGitHubGrant(ctx context.Context, id string) (*store.StepGitHubGrant, error)
	ListStepGitHubGrants(ctx context.Context, runID string) ([]*store.StepGitHubGrant, error)
	DeleteStepGitHubGrant(ctx context.Context, id string) error
	InsertStepGitHubToken(ctx context.Context, t *store.StepGitHubToken) (bool, error)
	DeleteStepGitHubToken(ctx context.Context, t *store.StepGitHubToken) (bool, error)
	StepGitHubTokens(ctx context.Context, grantID string) ([]*store.StepGitHubToken, error)
	GetStepRun(ctx context.Context, runID, stepID string) (*store.StepRun, error)
}

// Sealer seals tokens at rest (the daemon's master key).
type Sealer interface {
	Seal(plaintext []byte) ([]byte, error)
	Open(box []byte) ([]byte, error)
}

// Minter mints and revokes installation tokens (the Provider).
type Minter interface {
	Mint(ctx context.Context, r integration.AppTokenRequest) (string, time.Time, error)
	Revoke(ctx context.Context, r integration.AppTokenRequest, token string) error
}

// Targets resolves the github integration's API and web bases and its
// guarded client (the integration hub).
type Targets interface {
	AppTarget(name string) (integration.AppTarget, error)
}

// Steps serves GitHub step access: the engine's grants and revocations,
// and the relay's authorization and tokens.
type Steps struct {
	Store   StepStore
	Key     Sealer
	Tokens  Minter
	Targets Targets
	// Integration is the integration whose App mints (github).
	Integration string
	// Profile is the run sessions' profile (workflows.profile), whose
	// relay serves the steps.
	Profile string
	Log     *slog.Logger
	// Now is the clock (tests); Sweep is how often ended attempts' grants
	// are revoked (default ten minutes).
	Now   func() time.Time
	Sweep time.Duration
}

var _ inject.GitHubSteps = (*Steps)(nil)

func (s *Steps) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Steps) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

func (s *Steps) integration() string {
	if s.Integration == "" {
		return "github"
	}
	return s.Integration
}

// Name implements the app component interface.
func (s *Steps) Name() string { return "github-steps" }

// Run revokes the grants of attempts that are no longer running: at once,
// for a daemon that crashed mid-step, and then every Sweep.
func (s *Steps) Run(ctx context.Context) error {
	every := s.Sweep
	if every <= 0 {
		every = 10 * time.Minute
	}
	s.SweepEnded(ctx)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			s.SweepEnded(ctx)
		}
	}
}

// SweepEnded revokes every grant whose attempt has ended.
func (s *Steps) SweepEnded(ctx context.Context) {
	grants, err := s.Store.ListStepGitHubGrants(ctx, "")
	if err != nil {
		s.log().Warn("github step access: list grants", "err", err)
		return
	}
	for _, g := range grants {
		if s.live(ctx, g) {
			continue
		}
		s.log().Info("github step access: revoking an ended attempt's grant", "run", g.RunID, "step", g.StepID, "attempt", g.Attempt)
		s.revoke(ctx, g)
	}
}

// live reports whether a grant's attempt may still run: its step run
// has not ended and has not moved past it. A grant issued for an attempt
// whose container has not started yet is live, since the step run still
// shows the previous attempt. A store error counts as live: the next
// sweep decides.
func (s *Steps) live(ctx context.Context, g *store.StepGitHubGrant) bool {
	sr, err := s.Store.GetStepRun(ctx, g.RunID, g.StepID)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	switch sr.Status {
	case store.StepPending, store.StepRunning, store.StepWaiting:
		return sr.Attempt <= g.Attempt
	}
	return false
}

// GrantGitHub issues a grant for one attempt and returns the variables
// its container gets. The request names the run, step, attempt,
// repositories, push list, permissions and installation; its Profile is
// the profile whose relay serves the step (an agent step's profile, or
// "" for the run sessions' profile). base is that profile's egress proxy
// relay (http://icaro-egress:3129).
func (s *Steps) GrantGitHub(ctx context.Context, req *store.StepGitHubGrant, base string) ([]string, error) {
	profile := req.Profile
	if profile == "" {
		profile = s.Profile
	}
	if base == "" {
		return nil, fmt.Errorf("profile %s's egress proxy has no relay for GitHub step access: configure the GitHub App (icaro integration github-app create)", profile)
	}
	t, err := s.Targets.AppTarget(s.integration())
	if err != nil {
		return nil, fmt.Errorf("github step access: %w", err)
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails (crypto/rand)
	g := &store.StepGitHubGrant{
		ID: store.NewID(), RunID: req.RunID, StepID: req.StepID, Attempt: req.Attempt, Profile: profile,
		Repositories: req.Repositories, Push: req.Push, Permissions: req.Permissions, Installation: req.Installation,
	}
	token := grantPrefix + g.ID + "." + base64.RawURLEncoding.EncodeToString(raw)
	g.TokenHash = crypto.HashToken(token)
	if err := s.Store.PutStepGitHubGrant(ctx, g); err != nil {
		return nil, fmt.Errorf("github step access: %w", err)
	}
	return inject.GitHubEnv(base, t.WebBase, token), nil
}

// RevokeGitHub revokes the grants of one attempt (when it ends).
func (s *Steps) RevokeGitHub(ctx context.Context, runID, stepID string, attempt int) {
	grants, err := s.Store.ListStepGitHubGrants(ctx, runID)
	if err != nil {
		s.log().Warn("github step access: list grants", "run", runID, "err", err)
		return
	}
	for _, g := range grants {
		if g.StepID == stepID && g.Attempt == attempt {
			s.revoke(ctx, g)
		}
	}
}

// revoke ends a grant's tokens on GitHub and forgets the grant. A token
// GitHub cannot revoke now still expires within the hour.
func (s *Steps) revoke(ctx context.Context, g *store.StepGitHubGrant) {
	toks, err := s.Store.StepGitHubTokens(ctx, g.ID)
	if err != nil {
		s.log().Warn("github step access: list tokens", "grant", g.ID, "err", err)
		return
	}
	if len(toks) > 0 {
		t, terr := s.Targets.AppTarget(s.integration())
		for _, tk := range toks {
			tok, oerr := s.open(tk.Sealed)
			switch {
			case terr != nil:
				err = terr
			case oerr != nil:
				err = oerr
			default:
				err = s.Tokens.Revoke(ctx, s.request(t, g, tk.Repository, tk.Scope), tok)
			}
			if err != nil {
				s.log().Warn("github step access: revoke token", "run", g.RunID, "step", g.StepID, "repository", tk.Repository, "err", err)
			}
		}
	}
	if err := s.Store.DeleteStepGitHubGrant(ctx, g.ID); err != nil {
		s.log().Warn("github step access: forget grant", "grant", g.ID, "err", err)
	}
}

// AuthorizeGitHub implements inject.GitHubSteps.
func (s *Steps) AuthorizeGitHub(ctx context.Context, profile, token string) (inject.GitHubGrant, error) {
	rest, ok := strings.CutPrefix(token, grantPrefix)
	id, secret, ok2 := strings.Cut(rest, ".")
	if !ok || !ok2 || id == "" || secret == "" {
		return inject.GitHubGrant{}, refused("not a GitHub step token")
	}
	g, err := s.Store.GetStepGitHubGrant(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return inject.GitHubGrant{}, refused("no grant %s", id)
	}
	if err != nil {
		s.log().Error("github step access: read grant", "err", err)
		return inject.GitHubGrant{}, err
	}
	if g.Profile != profile {
		return inject.GitHubGrant{}, refused("grant %s is not for profile %s", id, profile)
	}
	if !crypto.ConstantTimeEqual(crypto.HashToken(token), g.TokenHash) {
		return inject.GitHubGrant{}, refused("forged token for grant %s", id)
	}
	sr, err := s.Store.GetStepRun(ctx, g.RunID, g.StepID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log().Error("github step access: read step run", "run", g.RunID, "step", g.StepID, "err", err)
		return inject.GitHubGrant{}, err
	}
	if err != nil || sr.Status != store.StepRunning || sr.Attempt != g.Attempt {
		s.log().Info("github step access: refused a request from an attempt that is not running", "run", g.RunID, "step", g.StepID, "attempt", g.Attempt)
		return inject.GitHubGrant{}, refused("step %s attempt %d of run %s is not running", g.StepID, g.Attempt, g.RunID)
	}
	return inject.GitHubGrant{ID: g.ID, RunID: g.RunID, StepID: g.StepID, Attempt: g.Attempt, Repositories: g.Repositories, Push: g.Push}, nil
}

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", inject.ErrRefused, fmt.Sprintf(format, args...))
}

// GitHubUpstream implements inject.GitHubSteps.
func (s *Steps) GitHubUpstream(context.Context) (inject.GitHubUpstream, error) {
	t, err := s.Targets.AppTarget(s.integration())
	if err != nil {
		return inject.GitHubUpstream{}, err
	}
	if t.Client == nil {
		return inject.GitHubUpstream{}, errors.New("the github integration has no HTTP client")
	}
	rt := t.Client.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	return inject.GitHubUpstream{API: t.APIBase, Git: t.WebBase, Transport: rt}, nil
}

// maxMintTries bounds GitHubToken's rounds. Two requests of one grant
// race in the store: the loser revokes its own token and reads the
// winner's, so a round is lost only to another request's insert or
// refresh.
const maxMintTries = 3

// GitHubToken implements inject.GitHubSteps. A grant with contents:
// write gets two tokens per repository: git's, with its permissions, and
// the REST API's, minted with contents: read, so the contents, refs and
// merge endpoints cannot write past the push list the relay checks on
// git (ADR 0063 §7).
func (s *Steps) GitHubToken(ctx context.Context, grant inject.GitHubGrant, repository string, git bool) (string, error) {
	g, err := s.Store.GetStepGitHubGrant(ctx, grant.ID)
	if err != nil {
		return "", err
	}
	t, err := s.Targets.AppTarget(s.integration())
	if err != nil {
		return "", err
	}
	scope := ""
	if !git && g.Permissions["contents"] == "write" {
		scope = store.TokenScopeAPI
	}
	req := s.request(t, g, repository, scope)
	for range maxMintTries {
		toks, err := s.Store.StepGitHubTokens(ctx, g.ID)
		if err != nil {
			return "", err
		}
		for _, tk := range toks {
			if tk.Repository != repository || tk.Scope != scope {
				continue
			}
			if s.now().Before(tk.ExpiresAt.Add(-refreshAhead)) {
				return s.open(tk.Sealed)
			}
			if gone, _ := s.Store.DeleteStepGitHubToken(ctx, tk); gone {
				if old, err := s.open(tk.Sealed); err == nil {
					_ = s.Tokens.Revoke(ctx, req, old)
				}
			}
		}
		tok, exp, err := s.Tokens.Mint(ctx, req)
		if err != nil {
			return "", err
		}
		box, err := s.Key.Seal([]byte(tok))
		if err != nil {
			_ = s.Tokens.Revoke(ctx, req, tok)
			return "", err
		}
		won, err := s.Store.InsertStepGitHubToken(ctx, &store.StepGitHubToken{
			GrantID: g.ID, Repository: repository, Scope: scope, Sealed: base64.StdEncoding.EncodeToString(box), ExpiresAt: exp,
		})
		if err != nil || !won {
			_ = s.Tokens.Revoke(ctx, req, tok)
			if err != nil {
				return "", err
			}
			continue
		}
		return tok, nil
	}
	return "", fmt.Errorf("could not settle an installation token for %s", repository)
}

func (s *Steps) open(sealed string) (string, error) {
	box, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", fmt.Errorf("sealed token: %w", err)
	}
	b, err := s.Key.Open(box)
	if err != nil {
		return "", fmt.Errorf("sealed token: %w", err)
	}
	return string(b), nil
}

func (s *Steps) request(t integration.AppTarget, g *store.StepGitHubGrant, repository, scope string) integration.AppTokenRequest {
	host := t.Host
	if u, err := url.Parse(t.APIBase); err == nil && u.Hostname() != "" {
		host = strings.ToLower(u.Hostname())
	}
	perms := g.Permissions
	if scope == store.TokenScopeAPI {
		perms = make(map[string]string, len(g.Permissions))
		for k, v := range g.Permissions {
			perms[k] = v
		}
		perms["contents"] = "read"
	}
	return integration.AppTokenRequest{
		Integration: s.integration(), Host: host, APIBase: t.APIBase, Installation: g.Installation,
		Repository: repository, Permissions: perms, Client: t.Client,
	}
}
