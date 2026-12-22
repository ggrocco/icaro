package githubapp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"icaro/internal/integration"
	"icaro/internal/store"
)

// Setup errors, mapped by the service layer.
var (
	// ErrNotFound is an unknown flow.
	ErrNotFound = errors.New("not found")
	// ErrInvalid is a request Setup refuses.
	ErrInvalid = errors.New("invalid")
	// ErrState is a callback whose state is unknown, used or expired.
	ErrState = errors.New("unknown, used or expired state")
)

// Homepage is the App's homepage when the daemon has no public URL.
const Homepage = "https://github.com/ggrocco/icaro"

// flowTTL is how long a setup flow's state is accepted (ADR 0041).
const flowTTL = 10 * time.Minute

// maxFlows bounds the pending flows held in memory.
const maxFlows = 16

// SetupStore is the slice of the store setup and status read.
type SetupStore interface {
	PutGitHubApp(ctx context.Context, a *store.GitHubApp) error
	GetGitHubApp(ctx context.Context, host string) (*store.GitHubApp, error)
	ListGitHubInstallations(ctx context.Context) ([]*store.GitHubInstallation, error)
}

// LastErrors reports the provider's last token failure on a host.
type LastErrors interface {
	LastError(ctx context.Context, host string) (TokenError, bool)
}

// SetupOptions configure Setup.
type SetupOptions struct {
	// Target returns an integration's API, client and App defaults.
	Target func(integration string) (integration.AppTarget, error)
	// SaveCredential stores `<integration>.<name>` with the binding the
	// integration plans for it (icaro credential add's path).
	SaveCredential func(ctx context.Context, integration, name, value string) error
	// Secrets resolves credentials through their host binding.
	Secrets Credentials
	Store   SetupStore
	// Tokens is the provider, for the last token error; may be nil.
	Tokens LastErrors
	// PublicURL is daemon.public_url; without it the App's webhook is
	// inactive and GitHub redirects to the UI listener.
	PublicURL string
	// UIBase opens the loopback UI listener and returns its URL.
	UIBase func() (string, error)
	Log    *slog.Logger
	Now    func() time.Time
}

// Setup runs the GitHub App Manifest flow and records Apps (ADR 0041).
// Pending flows live in memory, owned by the goroutine in Run.
type Setup struct {
	o    SetupOptions
	reqs chan func(map[string]*flow)
}

// Flow is a setup flow as the CLI and the UI see it.
type Flow struct {
	ID          string    `json:"id"`
	Integration string    `json:"integration"`
	StartURL    string    `json:"start_url"`
	ExpiresAt   time.Time `json:"expires_at"`
	// Status is pending, done or failed.
	Status        string   `json:"status"`
	Error         string   `json:"error,omitempty"`
	WebhookActive bool     `json:"webhook_active"`
	App           *AppInfo `json:"app,omitempty"`
}

// AppInfo is a configured App's public facts.
type AppInfo struct {
	AppID      string `json:"app_id"`
	Slug       string `json:"slug,omitempty"`
	Owner      string `json:"owner,omitempty"`
	HTMLURL    string `json:"html_url,omitempty"`
	InstallURL string `json:"install_url,omitempty"`
}

// StartForm is what the start page posts to GitHub.
type StartForm struct {
	// Action is GitHub's "new App" URL, with the state.
	Action string
	// Manifest is the App manifest, as JSON.
	Manifest string
	// WebOrigin is the GitHub web origin the form may post to.
	WebOrigin string
}

type flow struct {
	view     Flow
	state    string
	form     StartForm
	target   integration.AppTarget
	consumed bool
}

// NewSetup returns a Setup; Run must be running for it to answer.
func NewSetup(o SetupOptions) *Setup {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Setup{o: o, reqs: make(chan func(map[string]*flow))}
}

// Name implements the app component interface.
func (s *Setup) Name() string { return "github-app-setup" }

// Run owns the pending flows until ctx ends.
func (s *Setup) Run(ctx context.Context) error {
	flows := map[string]*flow{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case f := <-s.reqs:
			f(flows)
		}
	}
}

func (s *Setup) do(ctx context.Context, f func(map[string]*flow)) error {
	done := make(chan struct{})
	select {
	case s.reqs <- func(m map[string]*flow) { f(m); close(done) }:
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

// BeginRequest starts a flow.
type BeginRequest struct {
	Integration string `json:"integration"`
	// Org creates the App in an organisation; empty for the user.
	Org string `json:"org"`
	// Name is the App's name; empty for icaro-<random>.
	Name string `json:"name"`
}

var loginRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// Begin builds the App manifest and returns a pending flow whose
// StartURL the user opens.
func (s *Setup) Begin(ctx context.Context, req BeginRequest) (*Flow, error) {
	if req.Integration == "" {
		req.Integration = "github"
	}
	if req.Org != "" && !loginRE.MatchString(req.Org) {
		return nil, fmt.Errorf("%w: %q is not a GitHub organisation name", ErrInvalid, req.Org)
	}
	if req.Name == "" {
		req.Name = "icaro-" + randomToken(4)
	}
	if err := checkAppName(req.Name); err != nil {
		return nil, err
	}
	t, err := s.o.Target(req.Integration)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(s.o.PublicURL, "/")
	if base == "" {
		if s.o.UIBase == nil {
			return nil, fmt.Errorf("%w: neither daemon.public_url nor the UI listener is available for GitHub's redirect", ErrInvalid)
		}
		if base, err = s.o.UIBase(); err != nil {
			return nil, err
		}
		base = strings.TrimRight(base, "/")
	}
	f := &flow{state: randomToken(32), target: t}
	f.view = Flow{
		ID: randomToken(16), Integration: req.Integration, Status: "pending",
		ExpiresAt: s.o.Now().Add(flowTTL), WebhookActive: s.o.PublicURL != "",
		StartURL: base + "/github-app/start?state=" + url.QueryEscape(f.state),
	}
	manifest, err := json.Marshal(appManifest(req, t, base, s.o.PublicURL != ""))
	if err != nil {
		return nil, err
	}
	action := t.WebBase + "/settings/apps/new"
	if req.Org != "" {
		action = t.WebBase + "/organizations/" + url.PathEscape(req.Org) + "/settings/apps/new"
	}
	f.form = StartForm{Action: action + "?state=" + url.QueryEscape(f.state), Manifest: string(manifest), WebOrigin: t.WebBase}
	var full bool
	now := s.o.Now()
	err = s.do(ctx, func(m map[string]*flow) {
		prune(m, now)
		if len(m) >= maxFlows {
			full = true
			return
		}
		m[f.view.ID] = f
	})
	if err != nil {
		return nil, err
	}
	if full {
		return nil, fmt.Errorf("%w: %d GitHub App setups are already pending; finish or wait for one", ErrInvalid, maxFlows)
	}
	v := f.view
	return &v, nil
}

// appManifest is GitHub's App manifest for the target.
func appManifest(req BeginRequest, t integration.AppTarget, base string, public bool) map[string]any {
	home := Homepage
	if public {
		home = base
	}
	m := map[string]any{
		"name":                req.Name,
		"url":                 home,
		"public":              false,
		"redirect_url":        base + "/github-app/callback",
		"default_permissions": t.Permissions,
		"default_events":      t.Events,
		"hook_attributes":     map[string]any{"url": base + "/hooks/" + req.Integration, "active": public},
	}
	if !public {
		// An App whose webhook is inactive is subscribed to no events.
		m["default_events"] = []string{}
	}
	return m
}

// prune drops flows past their expiry.
func prune(m map[string]*flow, now time.Time) {
	for id, f := range m {
		if !now.Before(f.view.ExpiresAt) && f.view.Status == "pending" {
			delete(m, id)
		}
		if now.Sub(f.view.ExpiresAt) > flowTTL {
			delete(m, id)
		}
	}
}

// Flow returns a flow by id.
func (s *Setup) Flow(ctx context.Context, id string) (*Flow, error) {
	var v *Flow
	now := s.o.Now()
	err := s.do(ctx, func(m map[string]*flow) {
		prune(m, now)
		if f, ok := m[id]; ok {
			c := f.view
			v = &c
		}
	})
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, fmt.Errorf("%w: setup flow %q", ErrNotFound, id)
	}
	return v, nil
}

// Start returns the form the start page posts to GitHub, for a pending
// flow's state. It does not use the state up.
func (s *Setup) Start(ctx context.Context, state string) (StartForm, error) {
	var form StartForm
	var ok bool
	now := s.o.Now()
	err := s.do(ctx, func(m map[string]*flow) {
		if f := byState(m, state); f != nil && !f.consumed && now.Before(f.view.ExpiresAt) {
			form, ok = f.form, true
		}
	})
	if err != nil {
		return StartForm{}, err
	}
	if !ok {
		return StartForm{}, ErrState
	}
	return form, nil
}

func byState(m map[string]*flow, state string) *flow {
	if state == "" {
		return nil
	}
	for _, f := range m {
		if f.state == state {
			return f
		}
	}
	return nil
}

// conversion is the part of GitHub's manifest conversion the daemon
// keeps. The response also holds the OAuth client id and secret, which
// are not decoded, so they are discarded with the body.
type conversion struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	HTMLURL       string `json:"html_url"`
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhook_secret"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// Complete handles GitHub's redirect: it uses the state up, exchanges the
// code, stores the App's credentials with their binding and records the
// App. A state is accepted once, within ten minutes.
func (s *Setup) Complete(ctx context.Context, state, code string) (*Flow, error) {
	var f *flow
	now := s.o.Now()
	err := s.do(ctx, func(m map[string]*flow) {
		if c := byState(m, state); c != nil && !c.consumed && now.Before(c.view.ExpiresAt) {
			c.consumed = true
			f = c
		}
	})
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, ErrState
	}
	app, cerr := s.convert(ctx, f, code)
	err = s.do(ctx, func(map[string]*flow) {
		if cerr != nil {
			f.view.Status, f.view.Error = "failed", cerr.Error()
			return
		}
		f.view.Status, f.view.App = "done", app
	})
	if err != nil {
		return nil, err
	}
	v := f.view
	if cerr != nil {
		s.o.Log.Warn("github app setup failed", "err", cerr)
		return &v, cerr
	}
	s.o.Log.Info("github app created", "app_id", app.AppID, "slug", app.Slug)
	return &v, nil
}

var codeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func (s *Setup) convert(ctx context.Context, f *flow, code string) (*AppInfo, error) {
	if !codeRE.MatchString(code) {
		return nil, errors.New("GitHub's redirect carried no valid code")
	}
	status, raw, err := request(ctx, f.target, http.MethodPost, "/app-manifests/"+code+"/conversions", "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusCreated {
		return nil, fmt.Errorf("convert the App manifest: HTTP %d: %s", status, snippet(raw))
	}
	var c conversion
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("convert the App manifest: %w", err)
	}
	if c.ID <= 0 || c.PEM == "" {
		return nil, errors.New("convert the App manifest: GitHub returned no App id or key")
	}
	id := strconv.FormatInt(c.ID, 10)
	creds := [][2]string{{integration.CredAppID, id}, {integration.CredAppPrivateKey, c.PEM}}
	if c.WebhookSecret != "" {
		creds = append(creds, [2]string{"webhook_secret", c.WebhookSecret})
	}
	for _, cr := range creds {
		if err := s.o.SaveCredential(ctx, f.view.Integration, cr[0], cr[1]); err != nil {
			return nil, fmt.Errorf("store %s.%s: %w", f.view.Integration, cr[0], err)
		}
	}
	return s.record(ctx, f.target, id, c.Slug, c.Owner.Login, c.HTMLURL)
}

// record stores the App's public facts for its host.
func (s *Setup) record(ctx context.Context, t integration.AppTarget, id, slug, owner, htmlURL string) (*AppInfo, error) {
	if !strings.HasPrefix(htmlURL, "https://") && !strings.HasPrefix(htmlURL, "http://") {
		htmlURL = ""
	}
	if !slugRE.MatchString(slug) {
		slug = ""
	}
	if s.o.Store != nil {
		if err := s.o.Store.PutGitHubApp(ctx, &store.GitHubApp{Host: t.Host, AppID: id, Slug: slug, Owner: owner, HTMLURL: htmlURL}); err != nil {
			return nil, err
		}
	}
	return &AppInfo{AppID: id, Slug: slug, Owner: owner, HTMLURL: htmlURL, InstallURL: installURL(t, slug)}, nil
}

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

// installURL is where the App is installed: /apps/<slug> on github.com,
// /github-apps/<slug> on GitHub Enterprise Server.
func installURL(t integration.AppTarget, slug string) string {
	if slug == "" {
		return ""
	}
	if t.WebBase == "https://github.com" {
		return t.WebBase + "/apps/" + slug + "/installations/new"
	}
	return t.WebBase + "/github-apps/" + slug + "/installations/new"
}

// UseExisting checks an App made by hand (its id and private key) with
// GET /app, then stores both credentials and records the App.
func (s *Setup) UseExisting(ctx context.Context, integ, appID, pemKey string) (*AppInfo, error) {
	if integ == "" {
		integ = "github"
	}
	appID = strings.TrimSpace(appID)
	if _, err := strconv.ParseUint(appID, 10, 63); err != nil {
		return nil, fmt.Errorf("%w: app id %q is not a number", ErrInvalid, appID)
	}
	key, err := ParsePrivateKey(pemKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	t, err := s.o.Target(integ)
	if err != nil {
		return nil, err
	}
	jwt, err := SignJWT(appID, key, s.o.Now())
	if err != nil {
		return nil, err
	}
	got, err := getApp(ctx, t, jwt)
	if err != nil {
		// The id and key are what GitHub refused.
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if strconv.FormatInt(got.ID, 10) != appID {
		return nil, fmt.Errorf("%w: the key belongs to App %d, not %s", ErrInvalid, got.ID, appID)
	}
	for _, cr := range [][2]string{{integration.CredAppID, appID}, {integration.CredAppPrivateKey, pemKey}} {
		if err := s.o.SaveCredential(ctx, integ, cr[0], cr[1]); err != nil {
			return nil, fmt.Errorf("store %s.%s: %w", integ, cr[0], err)
		}
	}
	s.o.Log.Info("github app configured", "app_id", appID, "slug", got.Slug)
	return s.record(ctx, t, appID, got.Slug, got.Owner.Login, got.HTMLURL)
}

// appResponse is GET /app.
type appResponse struct {
	ID      int64  `json:"id"`
	Slug    string `json:"slug"`
	HTMLURL string `json:"html_url"`
	Owner   struct {
		Login string `json:"login"`
	} `json:"owner"`
	// Permissions and Events are what the App asks of its installations.
	Permissions map[string]string `json:"permissions"`
	Events      []string          `json:"events"`
}

func getApp(ctx context.Context, t integration.AppTarget, jwt string) (*appResponse, error) {
	status, raw, err := request(ctx, t, http.MethodGet, "/app", jwt)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GitHub refused the App's JWT (GET /app): HTTP %d: %s", status, snippet(raw))
	}
	var a appResponse
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("GET /app: %w", err)
	}
	return &a, nil
}

// request sends one API call to the target, with bearer auth when given.
func request(ctx context.Context, t integration.AppTarget, method, path, bearer string) (int, []byte, error) {
	r := integration.AppTokenRequest{APIBase: t.APIBase, Client: t.Client}
	return (&Provider{}).call(ctx, r, method, path, bearer, nil)
}

// checkAppName refuses a name GitHub would not take.
func checkAppName(name string) error {
	if utf8.RuneCountInString(name) > 34 || strings.TrimSpace(name) == "" {
		return fmt.Errorf("%w: an App name has 1 to 34 characters", ErrInvalid)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: the App name has a control character", ErrInvalid)
		}
	}
	return nil
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
