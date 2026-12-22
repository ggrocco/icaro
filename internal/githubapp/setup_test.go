package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icaro/internal/doctor"
	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/store"
)

// setupGitHub answers the App Manifest conversion, GET /app and the
// App's hook config as GitHub does.
type setupGitHub struct {
	srv        *httptest.Server
	appID      int64
	hookURL    string
	conversion int // status of the conversion; 201 by default
	// convertBody and appBody replace the answers when set.
	convertBody string
	appBody     string
	converts    atomic.Int32
	auth        atomic.Value // the conversion's Authorization header
}

const clientSecret = "CLIENT-SECRET-must-not-be-kept"

func newSetupGitHub(t *testing.T) *setupGitHub {
	g := &setupGitHub{appID: 777, conversion: http.StatusCreated}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake := &fakeGitHub{t: t}
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app-manifests/") && strings.HasSuffix(r.URL.Path, "/conversions"):
			g.converts.Add(1)
			g.auth.Store(r.Header.Get("Authorization"))
			if g.conversion != http.StatusCreated {
				w.WriteHeader(g.conversion)
				_, _ = io.WriteString(w, `{"message":"code expired"}`)
				return
			}
			if g.convertBody != "" {
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, g.convertBody)
				return
			}
			b, _ := json.Marshal(map[string]any{
				"id": g.appID, "slug": "icaro-x", "html_url": "https://github.com/apps/icaro-x", "owner": map[string]any{"login": "acme"},
				"pem": pkcs1PEM(testKey), "webhook_secret": "whsec-1", "client_id": "Iv1.abc", "client_secret": clientSecret,
			})
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(b)
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			if !fake.checkJWT(r) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
				return
			}
			if g.appBody != "" {
				_, _ = io.WriteString(w, g.appBody)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"slug":"icaro-x","html_url":"https://github.com/apps/icaro-x","owner":{"login":"acme"},"permissions":{"metadata":"read","issues":"write","contents":"read"},"events":["push","issues"]}`, g.appID)
		case r.Method == http.MethodGet && r.URL.Path == "/app/hook/config":
			if g.hookURL == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"url":%q,"content_type":"json"}`, g.hookURL)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *setupGitHub) target(web string) integration.AppTarget {
	u, _ := url.Parse(g.srv.URL)
	return integration.AppTarget{
		APIBase: g.srv.URL, Host: u.Hostname(), WebBase: web, Client: g.srv.Client(),
		Permissions: map[string]string{"metadata": "read", "issues": "write"}, Events: []string{"push"},
	}
}

// memSecrets is a secret store whose credentials are bound to one host.
type memSecrets struct {
	vals    map[string]string
	host    string
	failSet string
	// unbound is a credential bound to no host.
	unbound string
}

func (m *memSecrets) ResolveFor(_ context.Context, name, host string) (string, error) {
	if name == m.unbound {
		return "", fmt.Errorf("%w: %s", secrets.ErrHostNotAllowed, name)
	}
	return fakeSecrets{vals: m.vals, host: m.host}.ResolveFor(context.Background(), name, host)
}

func (m *memSecrets) save(_ context.Context, integ, name, value string) error {
	if name == m.failSet {
		return errors.New("refused")
	}
	m.vals[integ+"."+name] = value
	return nil
}

type memStore struct {
	apps     map[string]*store.GitHubApp
	installs []*store.GitHubInstallation
	err      error
}

func (m *memStore) PutGitHubApp(_ context.Context, a *store.GitHubApp) error {
	if m.err != nil {
		return m.err
	}
	m.apps[a.Host] = a
	return nil
}

func (m *memStore) GetGitHubApp(_ context.Context, host string) (*store.GitHubApp, error) {
	if m.err != nil {
		return nil, m.err
	}
	a, ok := m.apps[host]
	if !ok {
		return nil, store.ErrNotFound
	}
	return a, nil
}

func (m *memStore) ListGitHubInstallations(context.Context) ([]*store.GitHubInstallation, error) {
	return m.installs, m.err
}

type setupFixture struct {
	g     *setupGitHub
	sec   *memSecrets
	st    *memStore
	setup *Setup
	now   time.Time
	web   string
}

func newSetupFixture(t *testing.T, public string) *setupFixture {
	t.Helper()
	g := newSetupGitHub(t)
	u, _ := url.Parse(g.srv.URL)
	f := &setupFixture{g: g, sec: &memSecrets{vals: map[string]string{}, host: u.Hostname()}, st: &memStore{apps: map[string]*store.GitHubApp{}},
		now: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC), web: "https://github.com"}
	f.setup = NewSetup(SetupOptions{
		Target: func(integ string) (integration.AppTarget, error) {
			if integ != "github" {
				return integration.AppTarget{}, fmt.Errorf("%w: %s", ErrNotFound, integ)
			}
			return g.target(f.web), nil
		},
		SaveCredential: f.sec.save, Secrets: f.sec, Store: f.st, PublicURL: public,
		UIBase: func() (string, error) { return "http://127.0.0.1:8787", nil },
		Now:    func() time.Time { return f.now },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.setup.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return f
}

func stateOf(t *testing.T, fl *Flow) string {
	t.Helper()
	u, err := url.Parse(fl.StartURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

// The flow builds the manifest, accepts its state once, stores the three
// credentials and keeps no client secret.
func TestManifestFlow(t *testing.T) {
	f := newSetupFixture(t, "")
	ctx := context.Background()
	fl, err := f.setup.Begin(ctx, BeginRequest{Org: "acme", Name: "Ícaro CI"})
	if err != nil {
		t.Fatal(err)
	}
	if fl.Status != "pending" || fl.WebhookActive || !strings.HasPrefix(fl.StartURL, "http://127.0.0.1:8787/github-app/start?state=") || !fl.ExpiresAt.Equal(f.now.Add(10*time.Minute)) {
		t.Fatalf("%+v", fl)
	}
	state := stateOf(t, fl)
	if len(state) < 40 {
		t.Fatalf("state %q is too short", state)
	}
	form, err := f.setup.Start(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	if form.Action != "https://github.com/organizations/acme/settings/apps/new?state="+url.QueryEscape(state) || form.WebOrigin != "https://github.com" {
		t.Fatalf("%+v", form)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(form.Manifest), &m); err != nil {
		t.Fatal(err)
	}
	hook := m["hook_attributes"].(map[string]any)
	if m["name"] != "Ícaro CI" || m["public"] != false || m["url"] != Homepage || m["redirect_url"] != "http://127.0.0.1:8787/github-app/callback" ||
		hook["active"] != false || hook["url"] != "http://127.0.0.1:8787/hooks/github" || len(m["default_events"].([]any)) != 0 ||
		m["default_permissions"].(map[string]any)["issues"] != "write" {
		t.Fatalf("without a public URL: %v", m)
	}
	// The start page may be reloaded; it does not use the state up.
	if _, err := f.setup.Start(ctx, state); err != nil {
		t.Fatal(err)
	}
	if _, err := f.setup.Complete(ctx, "wrong-state", "abc123"); !errors.Is(err, ErrState) {
		t.Fatalf("wrong state: %v", err)
	}
	done, err := f.setup.Complete(ctx, state, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "done" || done.App.AppID != "777" || done.App.Slug != "icaro-x" || done.App.InstallURL != "https://github.com/apps/icaro-x/installations/new" {
		t.Fatalf("%+v %+v", done, done.App)
	}
	if got, _ := f.g.auth.Load().(string); got != "" {
		t.Fatalf("the conversion sent Authorization %q", got)
	}
	if f.sec.vals["github.app_id"] != "777" || !strings.Contains(f.sec.vals["github.app_private_key"], "RSA PRIVATE KEY") || f.sec.vals["github.webhook_secret"] != "whsec-1" || len(f.sec.vals) != 3 {
		t.Fatalf("credentials %v", keys(f.sec.vals))
	}
	for k, v := range f.sec.vals {
		if strings.Contains(k, "client") || v == clientSecret {
			t.Fatalf("client secret kept as %s", k)
		}
	}
	if b, _ := json.Marshal(done); strings.Contains(string(b), clientSecret) || strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatalf("flow leaks: %s", b)
	}
	if a := f.st.apps[f.sec.host]; a == nil || a.AppID != "777" || a.Slug != "icaro-x" || a.Owner != "acme" {
		t.Fatalf("record %+v", a)
	}
	// The state is used up.
	if _, err := f.setup.Complete(ctx, state, "abc123"); !errors.Is(err, ErrState) {
		t.Fatalf("reused state: %v", err)
	}
	if _, err := f.setup.Start(ctx, state); !errors.Is(err, ErrState) {
		t.Fatalf("start after use: %v", err)
	}
	if got, err := f.setup.Flow(ctx, fl.ID); err != nil || got.Status != "done" || got.App == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if f.g.converts.Load() != 1 {
		t.Fatalf("%d conversions", f.g.converts.Load())
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// With daemon.public_url the webhook is active, subscribed to the
// manifest's events, and GitHub redirects there; on GHES the App is
// created and installed on the server's own host.
func TestManifestFlowPublic(t *testing.T) {
	f := newSetupFixture(t, "https://icaro.example.com/")
	f.web = "https://ghe.corp.example"
	ctx := context.Background()
	fl, err := f.setup.Begin(ctx, BeginRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !fl.WebhookActive || !strings.HasPrefix(fl.StartURL, "https://icaro.example.com/github-app/start?state=") {
		t.Fatalf("%+v", fl)
	}
	form, _ := f.setup.Start(ctx, stateOf(t, fl))
	var m map[string]any
	_ = json.Unmarshal([]byte(form.Manifest), &m)
	hook := m["hook_attributes"].(map[string]any)
	if !strings.HasPrefix(form.Action, "https://ghe.corp.example/settings/apps/new?state=") || !strings.HasPrefix(m["name"].(string), "icaro-") ||
		m["url"] != "https://icaro.example.com" || hook["active"] != true || hook["url"] != "https://icaro.example.com/hooks/github" ||
		fmt.Sprint(m["default_events"]) != "[push]" {
		t.Fatalf("%+v %v", form, m)
	}
	done, err := f.setup.Complete(ctx, stateOf(t, fl), "code-2")
	if err != nil || done.App.InstallURL != "https://ghe.corp.example/github-apps/icaro-x/installations/new" {
		t.Fatalf("%+v %v", done, err)
	}
}

// A state is accepted for ten minutes; a failed exchange or storage fails
// the flow and says why.
func TestManifestFlowFailures(t *testing.T) {
	f := newSetupFixture(t, "")
	ctx := context.Background()
	for _, req := range []BeginRequest{{Org: "-bad"}, {Org: "a/b"}, {Name: strings.Repeat("x", 35)}, {Name: " "}, {Name: "a\nb"}} {
		if _, err := f.setup.Begin(ctx, req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	if _, err := f.setup.Begin(ctx, BeginRequest{Integration: "gitlab"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("gitlab: %v", err)
	}
	if _, err := f.setup.Flow(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	fl, _ := f.setup.Begin(ctx, BeginRequest{})
	f.now = f.now.Add(10 * time.Minute)
	if _, err := f.setup.Start(ctx, stateOf(t, fl)); !errors.Is(err, ErrState) {
		t.Fatalf("expired start: %v", err)
	}
	if _, err := f.setup.Complete(ctx, stateOf(t, fl), "abc"); !errors.Is(err, ErrState) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := f.setup.Flow(ctx, fl.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an expired pending flow is dropped: %v", err)
	}
	if _, err := f.setup.Complete(ctx, "", "abc"); !errors.Is(err, ErrState) {
		t.Fatal("empty state accepted")
	}

	fl, _ = f.setup.Begin(ctx, BeginRequest{})
	got, err := f.setup.Complete(ctx, stateOf(t, fl), "bad code!")
	if err == nil || got.Status != "failed" || !strings.Contains(got.Error, "no valid code") || f.g.converts.Load() != 0 {
		t.Fatalf("%+v %v", got, err)
	}

	f.g.conversion = http.StatusUnprocessableEntity
	fl, _ = f.setup.Begin(ctx, BeginRequest{})
	if got, err := f.setup.Complete(ctx, stateOf(t, fl), "abc"); err == nil || !strings.Contains(got.Error, "HTTP 422: {\"message\":\"code expired\"}") {
		t.Fatalf("%+v %v", got, err)
	}
	f.g.conversion = http.StatusCreated

	f.sec.failSet = "app_private_key"
	fl, _ = f.setup.Begin(ctx, BeginRequest{})
	if got, err := f.setup.Complete(ctx, stateOf(t, fl), "abc"); err == nil || !strings.Contains(got.Error, "store github.app_private_key: refused") {
		t.Fatalf("%+v %v", got, err)
	}
	f.sec.failSet = ""

	f.st.err = errors.New("disk full")
	fl, _ = f.setup.Begin(ctx, BeginRequest{})
	if got, err := f.setup.Complete(ctx, stateOf(t, fl), "abc"); err == nil || !strings.Contains(got.Error, "disk full") {
		t.Fatalf("%+v %v", got, err)
	}
	f.st.err = nil

	// Finished flows stay readable for ten minutes past their expiry.
	f.now = f.now.Add(10 * time.Minute)
	if _, err := f.setup.Flow(ctx, fl.ID); err != nil {
		t.Fatalf("finished flow: %v", err)
	}
	f.now = f.now.Add(11 * time.Minute)
	if _, err := f.setup.Flow(ctx, fl.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old flow kept: %v", err)
	}
}

// Pending flows are bounded, and a missing redirect target is refused.
func TestManifestFlowLimits(t *testing.T) {
	f := newSetupFixture(t, "")
	ctx := context.Background()
	for i := 0; i < maxFlows; i++ {
		if _, err := f.setup.Begin(ctx, BeginRequest{}); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := f.setup.Begin(ctx, BeginRequest{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "already pending") {
		t.Fatalf("over the limit: %v", err)
	}
	f.now = f.now.Add(flowTTL)
	if _, err := f.setup.Begin(ctx, BeginRequest{}); err != nil {
		t.Fatalf("expired flows free room: %v", err)
	}

	f.setup.o.UIBase = func() (string, error) { return "", errors.New("ui listener is not running") }
	if _, err := f.setup.Begin(ctx, BeginRequest{}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatal(err)
	}
	f.setup.o.UIBase = nil
	if _, err := f.setup.Begin(ctx, BeginRequest{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	// A stopped setup answers with the context's error.
	stopped := NewSetup(SetupOptions{})
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := stopped.Flow(cctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := stopped.Start(cctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := stopped.Complete(cctx, "x", "y"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if stopped.Name() != "github-app-setup" {
		t.Fatal(stopped.Name())
	}
}

// An App made by hand is checked with GET /app before its credentials
// are stored.
func TestUseExisting(t *testing.T) {
	f := newSetupFixture(t, "")
	ctx := context.Background()
	key := pkcs1PEM(testKey)
	for _, c := range []struct{ id, key, want string }{
		{"abc", key, "not a number"},
		{"777", "nope", "invalid"},
		{"778", key, "belongs to App 777"},
	} {
		if _, err := f.setup.UseExisting(ctx, "", c.id, c.key); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.id, err)
		}
	}
	if len(f.sec.vals) != 0 {
		t.Fatalf("stored before the check: %v", keys(f.sec.vals))
	}
	if _, err := f.setup.UseExisting(ctx, "gitlab", "777", key); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	other, _ := rsaKey()
	if _, err := f.setup.UseExisting(ctx, "github", "777", other); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("wrong key: %v", err)
	}
	app, err := f.setup.UseExisting(ctx, "github", " 777 ", key)
	if err != nil || app.Slug != "icaro-x" || app.Owner != "acme" || app.InstallURL != "https://github.com/apps/icaro-x/installations/new" {
		t.Fatalf("%+v %v", app, err)
	}
	if f.sec.vals["github.app_id"] != "777" || f.sec.vals["github.app_private_key"] != key {
		t.Fatalf("%v", keys(f.sec.vals))
	}
	f.sec.failSet = "app_id"
	if _, err := f.setup.UseExisting(ctx, "github", "777", key); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
}

// Status says which auth actions use, with the App, its installations
// and the provider's last token error.
func TestStatus(t *testing.T) {
	f := newSetupFixture(t, "")
	ctx := context.Background()
	st, err := f.setup.Status(ctx, "")
	if err != nil || st.Mode != ModeNone || st.App != nil || st.AppID != "" || len(st.Installations) != 0 || st.Installations == nil {
		t.Fatalf("%+v %v", st, err)
	}
	f.sec.vals["github.token"] = "ghp_x"
	if st, _ := f.setup.Status(ctx, "github"); st.Mode != ModeToken {
		t.Fatalf("%+v", st)
	}
	f.sec.vals["github.app_id"] = "777\n"
	if st, _ := f.setup.Status(ctx, "github"); st.Mode != ModeToken {
		t.Fatalf("half an App is not App mode: %+v", st)
	}
	f.sec.vals["github.app_private_key"] = pkcs1PEM(testKey)
	f.st.apps[f.sec.host] = &store.GitHubApp{Host: f.sec.host, AppID: "777", Slug: "icaro-x"}
	f.st.installs = []*store.GitHubInstallation{{ID: 5, Account: "acme", Suspended: true}}
	f.setup.o.Tokens = lastErr{e: TokenError{Error: "github app token: HTTP 404", At: f.now}}
	st, err = f.setup.Status(ctx, "github")
	if err != nil || st.Mode != ModeApp || st.AppID != "777" || st.App.InstallURL == "" || len(st.Installations) != 1 || !st.Installations[0].Suspended ||
		st.LastTokenError == nil || st.WebBase != "https://github.com" {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := f.setup.Status(ctx, "gitlab"); err == nil {
		t.Fatal("gitlab")
	}
	f.st.err = errors.New("db down")
	if _, err := f.setup.Status(ctx, "github"); err == nil {
		t.Fatal("store error hidden")
	}
	f.st.err = nil
	f.setup.o.Secrets = nil
	if st, _ := f.setup.Status(ctx, "github"); st.Mode != ModeNone {
		t.Fatalf("%+v", st)
	}
}

type lastErr struct{ e TokenError }

func (l lastErr) LastError(context.Context, string) (TokenError, bool) { return l.e, l.e.Error != "" }

func rsaKey() (string, error) {
	k, err := generateTestKey()
	if err != nil {
		return "", err
	}
	return pkcs1PEM(k), nil
}

func runCheck(t *testing.T, cs []doctor.Check, name string) doctor.Result {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c.Run(context.Background())
		}
	}
	t.Fatalf("no check %q", name)
	return doctor.Result{}
}

// The doctor checks the App's credentials, its key, GitHub's answer to a
// JWT, its webhook and its installations.
func TestDoctorChecks(t *testing.T) {
	f := newSetupFixture(t, "")
	cs := f.setup.DoctorChecks("github")
	check := func(want doctor.Severity, detail string) {
		t.Helper()
		r := runCheck(t, cs, "github app")
		if r.Severity != want || !strings.Contains(r.Detail, detail) {
			t.Fatalf("%v %q, want %v %q", r.Severity, r.Detail, want, detail)
		}
	}
	check(doctor.OK, "no GitHub App configured")
	f.sec.vals["github.app_id"] = "777"
	check(doctor.Error, "github.app_private_key is missing; run: icaro credential add github app_private_key")
	delete(f.sec.vals, "github.app_id")
	f.sec.vals["github.app_private_key"] = "junk"
	check(doctor.Error, "github.app_id is missing")
	f.sec.vals["github.app_id"] = "777"
	check(doctor.Error, "github.app_private_key:")
	other, _ := rsaKey()
	f.sec.vals["github.app_private_key"] = other
	check(doctor.Error, "GitHub refused the App's JWT (GET /app): HTTP 401")
	f.sec.vals["github.app_private_key"] = pkcs1PEM(testKey)
	f.sec.vals["github.app_id"] = "776"
	check(doctor.Error, "github.app_id is 776, but the key belongs to App 777")
	f.sec.vals["github.app_id"] = "777"
	check(doctor.OK, "App icaro-x (id 777) accepts the key; no daemon.public_url")
	// An App made before the manifest grew lacks what the new actions
	// and events need (ADR 0063); admin counts as write.
	f.g.appBody = `{"id":777,"slug":"icaro-x","permissions":{"metadata":"read","issues":"read"},"events":[]}`
	check(doctor.Warning, "it lacks the permissions issues: write and it does not subscribe to the events push; add them in the App's settings")
	f.g.appBody = `{"id":777,"slug":"icaro-x","permissions":{"issues":"admin"},"events":["push"]}`
	check(doctor.Warning, "but it lacks the permissions metadata: read; add them")
	f.g.appBody = `{"id":777,"slug":"icaro-x","permissions":{"metadata":"read","issues":"admin"},"events":["push"]}`
	check(doctor.OK, "accepts the key")
	f.g.appBody = ""

	f.setup.o.PublicURL = "https://icaro.example.com/"
	check(doctor.Warning, "read its webhook: HTTP 404")
	f.g.hookURL = "https://old.example.com/hooks/github"
	check(doctor.Warning, `its webhook goes to "https://old.example.com/hooks/github", not https://icaro.example.com/hooks/github`)
	f.g.hookURL = "https://icaro.example.com/hooks/github"
	check(doctor.OK, "its webhook goes to https://icaro.example.com/hooks/github")

	// Credentials bound to another host cannot be used.
	host := f.sec.host
	f.sec.host = "elsewhere"
	check(doctor.Error, "github.app_id cannot be used for "+host)
	f.sec.host = host
	f.sec.unbound = "github.app_private_key"
	check(doctor.Error, "github.app_private_key cannot be used for "+host)
	f.sec.unbound = ""

	f.setup.o.Target = func(string) (integration.AppTarget, error) {
		return integration.AppTarget{}, errors.New("no github manifest")
	}
	check(doctor.Error, "no github manifest")

	inst := func(want doctor.Severity, detail string) {
		t.Helper()
		r := runCheck(t, cs, "github app installations")
		if r.Severity != want || !strings.Contains(r.Detail, detail) {
			t.Fatalf("%v %q", r.Severity, r.Detail)
		}
	}
	inst(doctor.OK, "0 installation(s) recorded, none suspended")
	// A removed installation is not counted.
	f.st.installs = []*store.GitHubInstallation{{ID: 1, Account: "a"}, {ID: 2, Account: "gone", Removed: true}}
	inst(doctor.OK, "1 installation(s) recorded, none suspended")
	f.st.installs = []*store.GitHubInstallation{{ID: 1, Account: "a"}, {ID: 2, Account: "gone", Suspended: true, Removed: true}, {ID: 3, Account: "acme", Suspended: true}}
	inst(doctor.Warning, "suspended installation(s): acme (3)")
	f.st.err = errors.New("db down")
	inst(doctor.Error, "db down")
	f.setup.o.Store = nil
	inst(doctor.OK, "no store")
}

// A transport failure is reported, not hidden.
func TestDoctorUnreachableGitHub(t *testing.T) {
	f := newSetupFixture(t, "https://icaro.example.com")
	f.sec.vals["github.app_id"] = "777"
	f.sec.vals["github.app_private_key"] = pkcs1PEM(testKey)
	tgt := f.g.target("https://github.com")
	f.g.srv.Close()
	f.setup.o.Target = func(string) (integration.AppTarget, error) { return tgt, nil }
	r := runCheck(t, f.setup.DoctorChecks("github"), "github app")
	if r.Severity != doctor.Error || !strings.Contains(r.Detail, "github app request failed") {
		t.Fatalf("%v %q", r.Severity, r.Detail)
	}
}

func generateTestKey() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) }

// GitHub's answers are checked: a conversion without a key or with bad
// JSON fails the flow, and a slug or URL that is not one is not kept.
func TestUntrustedAnswers(t *testing.T) {
	f := newSetupFixture(t, "")
	ctx := context.Background()
	for body, want := range map[string]string{
		`not json`:              "convert the App manifest: invalid character",
		`{"id": 5}`:             "no App id or key",
		`{"pem": "x", "id": 0}`: "no App id or key",
	} {
		f.g.convertBody = body
		fl, _ := f.setup.Begin(ctx, BeginRequest{})
		if got, err := f.setup.Complete(ctx, stateOf(t, fl), "abc"); err == nil || !strings.Contains(got.Error, want) {
			t.Fatalf("%s: %+v %v", body, got, err)
		}
	}
	// No webhook secret: two credentials; an odd slug and URL are dropped.
	f.g.convertBody = `{"id": 9, "pem": "k", "slug": "../evil", "html_url": "javascript:alert(1)"}`
	fl, _ := f.setup.Begin(ctx, BeginRequest{})
	got, err := f.setup.Complete(ctx, stateOf(t, fl), "abc")
	if err != nil || got.App.Slug != "" || got.App.HTMLURL != "" || got.App.InstallURL != "" || len(f.sec.vals) != 2 {
		t.Fatalf("%+v %v %v", got.App, err, keys(f.sec.vals))
	}

	f.g.appBody = `{"id": 777`
	if _, err := f.setup.UseExisting(ctx, "github", "777", pkcs1PEM(testKey)); err == nil || !strings.Contains(err.Error(), "GET /app") {
		t.Fatal(err)
	}
	f.setup.o.Store = nil
	f.g.appBody = `{"id": 777, "slug": "s"}`
	if a, err := f.setup.UseExisting(ctx, "github", "777", pkcs1PEM(testKey)); err != nil || a.Slug != "s" {
		t.Fatalf("%+v %v", a, err)
	}
}

// The provider remembers the last token failure per host until a token
// is minted again.
func TestProviderLastError(t *testing.T) {
	p, _, r := setup(t, newFake(t), nil)
	ctx := context.Background()
	r.Repository = "acme/unknown"
	if _, err := p.Token(ctx, r); err == nil {
		t.Fatal("unknown repository")
	}
	e, ok := p.LastError(ctx, strings.ToUpper(r.Host))
	if !ok || !strings.Contains(e.Error, "acme/unknown") || e.At.IsZero() {
		t.Fatalf("%+v %v", e, ok)
	}
	r.Repository = "acme/app"
	if _, err := p.Token(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.LastError(ctx, r.Host); ok {
		t.Fatal("cleared by a success")
	}
}

func TestCheckAppNameLength(t *testing.T) {
	if err := checkAppName(strings.Repeat("é", 34)); err != nil {
		t.Fatalf("34 characters refused: %v", err)
	}
	if err := checkAppName(strings.Repeat("é", 35)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("35 characters: %v", err)
	}
}

func TestPruneKeepsFinishedFlowsForTheirTTL(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	done := func(expired time.Duration) *flow {
		return &flow{view: Flow{Status: "done", ExpiresAt: now.Add(-expired)}}
	}
	m := map[string]*flow{"edge": done(flowTTL), "past": done(flowTTL + time.Nanosecond), "fresh": done(time.Minute)}
	prune(m, now)
	if _, ok := m["edge"]; !ok {
		t.Fatal("a finished flow was dropped exactly at its TTL")
	}
	if _, ok := m["fresh"]; !ok {
		t.Fatal("a recently finished flow was dropped")
	}
	if _, ok := m["past"]; ok {
		t.Fatal("a finished flow past its TTL was kept")
	}
}
