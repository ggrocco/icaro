package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/inject"
	"icaro/internal/integration"
	"icaro/internal/store"
)

// stepStore is the real store with the step runs faked (tests are
// allowed a mutex).
type stepStore struct {
	*store.Store
	mu       sync.Mutex
	runs     map[string]*store.StepRun // run/step -> row
	runErr   error
	lose     int  // InsertStepGitHubToken answers false this many times
	phantom  bool // a lost insert leaves nothing in place
	listErr  error
	tokenErr error
}

func (s *stepStore) GetStepRun(_ context.Context, runID, stepID string) (*store.StepRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runErr != nil {
		return nil, s.runErr
	}
	r, ok := s.runs[runID+"/"+stepID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *stepStore) setRun(runID, stepID, status string, attempt int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[runID+"/"+stepID] = &store.StepRun{RunID: runID, StepID: stepID, Status: status, Attempt: attempt}
}

func (s *stepStore) InsertStepGitHubToken(ctx context.Context, t *store.StepGitHubToken) (bool, error) {
	s.mu.Lock()
	lose := s.lose > 0
	if lose {
		s.lose--
	}
	phantom := s.phantom
	s.mu.Unlock()
	if lose && phantom {
		return false, nil
	}
	if lose {
		// Another request won: its token is in place.
		_, _ = s.Store.InsertStepGitHubToken(ctx, &store.StepGitHubToken{GrantID: t.GrantID, Repository: t.Repository, Scope: t.Scope, Sealed: t.Sealed, ExpiresAt: t.ExpiresAt})
		return false, nil
	}
	return s.Store.InsertStepGitHubToken(ctx, t)
}

func (s *stepStore) ListStepGitHubGrants(ctx context.Context, runID string) ([]*store.StepGitHubGrant, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Store.ListStepGitHubGrants(ctx, runID)
}

func (s *stepStore) StepGitHubTokens(ctx context.Context, id string) ([]*store.StepGitHubToken, error) {
	if s.tokenErr != nil {
		return nil, s.tokenErr
	}
	return s.Store.StepGitHubTokens(ctx, id)
}

type targets struct {
	t   integration.AppTarget
	err error
}

func (f targets) AppTarget(string) (integration.AppTarget, error) { return f.t, f.err }

type stepsRig struct {
	steps *Steps
	st    *stepStore
	fake  *fakeGitHub
	clock *clock
}

func newStepsRig(t *testing.T) *stepsRig {
	t.Helper()
	f := newFake(t)
	p, c, r := setup(t, f, nil)
	db, err := store.Open(context.Background(), store.SQLite, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	key, err := crypto.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	st := &stepStore{Store: db, runs: map[string]*store.StepRun{}}
	tg := integration.AppTarget{APIBase: strings.TrimSuffix(r.APIBase, "/"), Host: r.Host, WebBase: "https://github.example", Client: r.Client}
	steps := &Steps{Store: st, Key: key, Tokens: p, Targets: targets{t: tg}, Profile: "workflow", Now: c.now}
	return &stepsRig{steps: steps, st: st, fake: f, clock: c}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func (r *stepsRig) grant(t *testing.T, attempt int) (string, inject.GitHubGrant) {
	t.Helper()
	ctx := context.Background()
	env, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN1", StepID: "push", Attempt: attempt, Repositories: []string{"acme/app"}, Push: []string{"icaro/issue-7"}, Permissions: map[string]string{"contents": "write", "metadata": "read"}, Installation: 0}, "http://icaro-egress:3129")
	if err != nil {
		t.Fatal(err)
	}
	tok := envMap(env)["GITHUB_TOKEN"]
	r.st.setRun("RUN1", "push", store.StepRunning, attempt)
	g, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok)
	if err != nil {
		t.Fatal(err)
	}
	return tok, g
}

func TestStepsGrantEnv(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	env, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN1", StepID: "push", Attempt: 1, Repositories: []string{"acme/app"}, Permissions: map[string]string{"contents": "read"}, Installation: 9}, "http://icaro-egress:3129/")
	if err != nil {
		t.Fatal(err)
	}
	m := envMap(env)
	tok := m["GITHUB_TOKEN"]
	if !strings.HasPrefix(tok, inject.TokenPrefix+"gh-") || m["GH_TOKEN"] != tok ||
		m["GITHUB_API_URL"] != "http://icaro-egress:3129/github/api" || m["GIT_CONFIG_COUNT"] != "2" ||
		m["GIT_CONFIG_KEY_0"] != "url.http://icaro-egress:3129/github/git/.insteadOf" || m["GIT_CONFIG_VALUE_0"] != "https://github.example/" ||
		m["GIT_CONFIG_KEY_1"] != "http.http://icaro-egress:3129/github/git/.extraHeader" || m["GIT_CONFIG_VALUE_1"] != "Authorization: Bearer "+tok {
		t.Fatal(m)
	}
	grants, _ := r.st.ListStepGitHubGrants(ctx, "RUN1")
	if len(grants) != 1 || grants[0].Installation != 9 || grants[0].TokenHash == tok || grants[0].TokenHash != crypto.HashToken(tok) {
		t.Fatalf("%+v", grants)
	}
	if _, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN1", StepID: "push", Attempt: 1, Installation: 0}, ""); err == nil || !strings.Contains(err.Error(), "no relay") {
		t.Fatal(err)
	}
	r.steps.Targets = targets{err: errors.New("integration \"github\" not found")}
	if _, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN1", StepID: "push", Attempt: 1, Installation: 0}, "http://x"); err == nil {
		t.Fatal("no github integration")
	}
}

func TestStepsAuthorize(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	tok, g := r.grant(t, 2)
	if g.RunID != "RUN1" || g.StepID != "push" || g.Attempt != 2 || g.Repositories[0] != "acme/app" || len(g.Push) != 1 || g.Push[0] != "icaro/issue-7" {
		t.Fatalf("%+v", g)
	}
	id := strings.SplitN(strings.TrimPrefix(tok, inject.TokenPrefix+"gh-"), ".", 2)[0]
	for name, tc := range map[string]struct{ profile, token string }{
		"not ours":      {"workflow", "sk-whatever"},
		"no secret":     {"workflow", inject.TokenPrefix + "gh-" + id + "."},
		"unknown grant": {"workflow", inject.TokenPrefix + "gh-NOPE.x"},
		"profile":       {"claude", tok},
		"forged":        {"workflow", inject.TokenPrefix + "gh-" + id + ".forged"},
	} {
		if _, err := r.steps.AuthorizeGitHub(ctx, tc.profile, tc.token); !errors.Is(err, inject.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r.st.setRun("RUN1", "push", store.StepRunning, 3)
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok); !errors.Is(err, inject.ErrRefused) {
		t.Fatal("a later attempt's step run refuses an earlier grant:", err)
	}
	r.st.setRun("RUN1", "push", store.StepSucceeded, 2)
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok); !errors.Is(err, inject.ErrRefused) {
		t.Fatal("an ended step:", err)
	}
	r.st.mu.Lock()
	delete(r.st.runs, "RUN1/push")
	r.st.mu.Unlock()
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok); !errors.Is(err, inject.ErrRefused) {
		t.Fatal("a missing step run:", err)
	}
	r.st.runErr = errors.New("db down")
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok); err == nil || errors.Is(err, inject.ErrRefused) {
		t.Fatal("a store error is not a refusal:", err)
	}
	r.st.runErr = nil
	_ = r.st.Close()
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok); err == nil || errors.Is(err, inject.ErrRefused) {
		t.Fatal(err)
	}
}

func TestStepsTokenMintsSealsAndReuses(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	_, g := r.grant(t, 1)
	tok, err := r.steps.GitHubToken(ctx, g, "acme/app", true)
	if err != nil || !strings.HasPrefix(tok, "ghs_token") {
		t.Fatal(tok, err)
	}
	if body := r.fake.mintBody.Load().(string); !strings.Contains(body, `"repositories":["app"]`) || !strings.Contains(body, `"contents":"write"`) {
		t.Fatal("minted for exactly the grant:", body)
	}
	again, err := r.steps.GitHubToken(ctx, g, "acme/app", true)
	if err != nil || again != tok || r.fake.mints.Load() != 1 {
		t.Fatal("reused while fresh:", again, err, r.fake.mints.Load())
	}
	toks, _ := r.st.StepGitHubTokens(ctx, g.ID)
	if len(toks) != 1 || strings.Contains(toks[0].Sealed, tok) || strings.Contains(toks[0].Sealed, "ghs_") {
		t.Fatal("the token is sealed at rest:", toks)
	}
	// Five minutes before expiry it is replaced, and the old one revoked.
	r.clock.set(r.fake.expires.Add(-4 * time.Minute))
	fresh, err := r.steps.GitHubToken(ctx, g, "acme/app", true)
	if err != nil || fresh == tok || r.fake.mints.Load() != 2 || r.fake.revokes.Load() != 1 {
		t.Fatal(fresh, err, r.fake.mints.Load(), r.fake.revokes.Load())
	}
}

func TestStepsTokenScopes(t *testing.T) {
	// With contents: write, git and the REST API get different tokens:
	// the API's is minted with contents: read (ADR 0063 §7).
	r := newStepsRig(t)
	ctx := context.Background()
	_, g := r.grant(t, 1)
	gitTok, err := r.steps.GitHubToken(ctx, g, "acme/app", true)
	if err != nil {
		t.Fatal(err)
	}
	if body := r.fake.mintBody.Load().(string); !strings.Contains(body, `"contents":"write"`) {
		t.Fatal("git's token writes:", body)
	}
	apiTok, err := r.steps.GitHubToken(ctx, g, "acme/app", false)
	if err != nil || apiTok == gitTok || r.fake.mints.Load() != 2 {
		t.Fatal(apiTok, err, r.fake.mints.Load())
	}
	if body := r.fake.mintBody.Load().(string); !strings.Contains(body, `"contents":"read"`) || !strings.Contains(body, `"metadata":"read"`) || strings.Contains(body, `"write"`) {
		t.Fatal("the API's token cannot write contents:", body)
	}
	if again, _ := r.steps.GitHubToken(ctx, g, "acme/app", false); again != apiTok || r.fake.mints.Load() != 2 {
		t.Fatal("each scope's token is reused")
	}
	if again, _ := r.steps.GitHubToken(ctx, g, "acme/app", true); again != gitTok {
		t.Fatal("each scope's token is reused")
	}
	gr, _ := r.st.GetStepGitHubGrant(ctx, g.ID)
	if gr.Permissions["contents"] != "write" {
		t.Fatal("the grant's permissions are not changed:", gr.Permissions)
	}
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 1)
	if r.fake.revokes.Load() != 2 {
		t.Fatal("both tokens are revoked:", r.fake.revokes.Load())
	}
}

func TestStepsReadOnlyGrantOneToken(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	env, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN9", StepID: "read", Attempt: 1, Profile: "coder", Repositories: []string{"acme/app"}, Permissions: map[string]string{"contents": "read"}}, "http://e:1")
	if err != nil {
		t.Fatal(err)
	}
	r.st.setRun("RUN9", "read", store.StepRunning, 1)
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", envMap(env)["GITHUB_TOKEN"]); !errors.Is(err, inject.ErrRefused) {
		t.Fatal("an agent profile's grant is served by that profile's relay only:", err)
	}
	g, err := r.steps.AuthorizeGitHub(ctx, "coder", envMap(env)["GITHUB_TOKEN"])
	if err != nil || g.Push != nil {
		t.Fatal(g, err)
	}
	a, _ := r.steps.GitHubToken(ctx, g, "acme/app", true)
	b, _ := r.steps.GitHubToken(ctx, g, "acme/app", false)
	if a == "" || a != b || r.fake.mints.Load() != 1 {
		t.Fatal("a read-only grant has one token for git and the API:", a, b, r.fake.mints.Load())
	}
	if _, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "R", StepID: "s", Attempt: 1, Profile: "coder"}, ""); err == nil || !strings.Contains(err.Error(), "profile coder's egress proxy") {
		t.Fatal(err)
	}
}

func TestStepsTokenRace(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	_, g := r.grant(t, 1)
	r.st.lose = 1
	tok, err := r.steps.GitHubToken(ctx, g, "acme/app", true)
	if err != nil {
		t.Fatal(err)
	}
	// The loser revoked its own token and returned the winner's.
	if r.fake.revokes.Load() != 1 || r.fake.mints.Load() != 1 {
		t.Fatal(r.fake.revokes.Load(), r.fake.mints.Load())
	}
	if again, _ := r.steps.GitHubToken(ctx, g, "acme/app", true); again != tok {
		t.Fatal("one token settled")
	}
	r.fake.installs["acme/lib"] = 42
	r.st.lose, r.st.phantom = maxMintTries, true
	if _, err := r.steps.GitHubToken(ctx, g, "acme/lib", true); err == nil || !strings.Contains(err.Error(), "could not settle") {
		t.Fatal(err)
	}
}

func TestStepsTokenErrors(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	_, g := r.grant(t, 1)
	if _, err := r.steps.GitHubToken(ctx, inject.GitHubGrant{ID: "nope"}, "acme/app", true); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := r.steps.GitHubToken(ctx, g, "acme/missing", true); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatal(err)
	}
	r.st.tokenErr = errors.New("db down")
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err == nil {
		t.Fatal("store error")
	}
	r.st.tokenErr = nil
	saved := r.steps.Targets
	r.steps.Targets = targets{err: errors.New("gone")}
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err == nil {
		t.Fatal("no target")
	}
	r.steps.Targets = saved
	r.steps.Key = badKey{}
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err == nil || r.fake.revokes.Load() != 1 {
		t.Fatal("a token that cannot be sealed is revoked:", err, r.fake.revokes.Load())
	}
	if _, err := r.steps.open("!!"); err == nil {
		t.Fatal("bad base64")
	}
	if _, err := r.steps.open("AAAA"); err == nil {
		t.Fatal("bad box")
	}
}

type badKey struct{}

func (badKey) Seal([]byte) ([]byte, error) { return nil, errors.New("sealed shut") }
func (badKey) Open([]byte) ([]byte, error) { return nil, errors.New("sealed shut") }

func TestStepsRevoke(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	tok, g := r.grant(t, 1)
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err != nil {
		t.Fatal(err)
	}
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 2) // another attempt: nothing
	if r.fake.revokes.Load() != 0 {
		t.Fatal("only the attempt's grants")
	}
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 1)
	if r.fake.revokes.Load() != 1 {
		t.Fatal(r.fake.revokes.Load())
	}
	if _, err := r.steps.AuthorizeGitHub(ctx, "workflow", tok); !errors.Is(err, inject.ErrRefused) {
		t.Fatal("a revoked grant's placeholder is refused:", err)
	}
	r.st.listErr = errors.New("db down")
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 1) // logged
	r.steps.SweepEnded(ctx)                      // logged
}

func TestStepsRevokeErrorsStillForget(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	_, g := r.grant(t, 1)
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err != nil {
		t.Fatal(err)
	}
	r.steps.Key = badKey{}
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 1)
	if gs, _ := r.st.ListStepGitHubGrants(ctx, ""); len(gs) != 0 {
		t.Fatal("the grant is forgotten even when its token cannot be revoked")
	}
	_, g = r.grant(t, 2)
	r.steps.Key, _ = crypto.NewKey()
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err != nil {
		t.Fatal(err)
	}
	saved := r.steps.Targets
	r.steps.Targets = targets{err: errors.New("gone")}
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 2)
	if gs, _ := r.st.ListStepGitHubGrants(ctx, ""); len(gs) != 0 {
		t.Fatal("forgotten without a target too")
	}
	r.steps.Targets = saved
	_, _ = r.grant(t, 3)
	r.st.tokenErr = errors.New("db down")
	r.steps.RevokeGitHub(ctx, "RUN1", "push", 3)
	r.st.tokenErr = nil
	if gs, _ := r.st.ListStepGitHubGrants(ctx, ""); len(gs) != 1 {
		t.Fatal("kept when its tokens cannot be listed, for the sweep")
	}
}

func TestStepsSweep(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	_, g := r.grant(t, 1)
	if _, err := r.steps.GitHubToken(ctx, g, "acme/app", true); err != nil {
		t.Fatal(err)
	}
	// A second grant on a step still running survives the sweep.
	if _, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN2", StepID: "build", Attempt: 1, Repositories: []string{"acme/app"}, Permissions: map[string]string{"contents": "read"}, Installation: 0}, "http://e:1"); err != nil {
		t.Fatal(err)
	}
	r.st.setRun("RUN2", "build", store.StepRunning, 1)
	// A grant issued for an attempt whose container is not up yet is
	// live; one for an attempt the step has moved past is not.
	if _, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN3", StepID: "next", Attempt: 2, Repositories: []string{"acme/app"}, Permissions: nil, Installation: 0}, "http://e:1"); err != nil {
		t.Fatal(err)
	}
	r.st.setRun("RUN3", "next", store.StepRunning, 1)
	if _, err := r.steps.GrantGitHub(ctx, &store.StepGitHubGrant{RunID: "RUN4", StepID: "old", Attempt: 1, Repositories: []string{"acme/app"}, Permissions: nil, Installation: 0}, "http://e:1"); err != nil {
		t.Fatal(err)
	}
	r.st.setRun("RUN4", "old", store.StepPending, 2)
	// A daemon that crashed mid-step finds its step run failed.
	r.st.setRun("RUN1", "push", store.StepFailed, 1)
	r.st.runErr = errors.New("db down")
	r.steps.SweepEnded(ctx)
	if gs, _ := r.st.ListStepGitHubGrants(ctx, ""); len(gs) != 4 {
		t.Fatal("a store error keeps the grants for the next sweep")
	}
	r.st.runErr = nil
	cctx, cancel := context.WithCancel(ctx)
	r.steps.Sweep = 5 * time.Millisecond
	done := make(chan error)
	go func() { done <- r.steps.Run(cctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		gs, _ := r.st.ListStepGitHubGrants(ctx, "")
		if len(gs) == 2 && gs[0].RunID != "RUN1" && gs[1].RunID != "RUN1" && gs[0].RunID != "RUN4" && gs[1].RunID != "RUN4" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not swept:", gs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.st.mu.Lock()
	delete(r.st.runs, "RUN2/build")
	r.st.runs["RUN3/next"].Status = store.StepSucceeded
	r.st.mu.Unlock()
	for {
		if gs, _ := r.st.ListStepGitHubGrants(ctx, ""); len(gs) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a grant whose step run is gone is swept")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r.fake.revokes.Load() != 1 {
		t.Fatal(r.fake.revokes.Load())
	}
}

func TestStepsUpstream(t *testing.T) {
	r := newStepsRig(t)
	ctx := context.Background()
	up, err := r.steps.GitHubUpstream(ctx)
	if err != nil || up.Git != "https://github.example" || up.Transport == nil || !strings.HasPrefix(up.API, "http") {
		t.Fatal(up, err)
	}
	tg := r.steps.Targets.(targets).t
	tg.Client = nil
	r.steps.Targets = targets{t: tg}
	if _, err := r.steps.GitHubUpstream(ctx); err == nil {
		t.Fatal("no client")
	}
	tg.Client = &http.Client{}
	r.steps.Targets = targets{t: tg}
	if up, err := r.steps.GitHubUpstream(ctx); err != nil || up.Transport != http.DefaultTransport {
		t.Fatal(up, err)
	}
	r.steps.Targets = targets{err: errors.New("gone")}
	if _, err := r.steps.GitHubUpstream(ctx); err == nil {
		t.Fatal("no target")
	}
	s := &Steps{}
	if s.Name() != "github-steps" || s.integration() != "github" || s.now().IsZero() || s.log() == nil {
		t.Fatal("defaults")
	}
	req := s.request(integration.AppTarget{APIBase: "https://GHE.example/api/v3", Host: "x"}, &store.StepGitHubGrant{}, "a/b", "")
	if u, _ := url.Parse(req.APIBase); req.Host != "ghe.example" || u.Path != "/api/v3" {
		t.Fatal(req)
	}
}
