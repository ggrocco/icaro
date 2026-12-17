package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/apiclient"
	"icaro/internal/crypto"
	"icaro/internal/githubapp"
	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/service"
	"icaro/internal/service/integrationsvc"
	"icaro/internal/store"
)

// fakeGitHubSetup answers GitHub's App manifest conversion.
func fakeGitHubSetup(t *testing.T) *httptest.Server {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/good-code/conversions" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		b, _ := json.Marshal(map[string]any{
			"id": 4242, "slug": "icaro-test", "html_url": "https://github.com/apps/icaro-test", "owner": map[string]any{"login": "acme"},
			"pem": pemKey, "webhook_secret": "whsec-test", "client_id": "Iv1.x", "client_secret": "client-secret-not-kept",
		})
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The App Manifest flow end to end over the API: an admin starts it, the
// browser pages take only the one-time state, and the credentials end up
// stored and bound.
func TestGitHubAppSetupRoutes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	sec := secrets.New(st, key)
	hub := integration.NewHub(integration.HubOptions{Dir: t.TempDir(), Store: st, Secrets: sec, Log: quiet})
	gh := fakeGitHubSetup(t)
	ghURL, _ := url.Parse(gh.URL)
	setup := githubapp.NewSetup(githubapp.SetupOptions{
		// The bundled manifest's target, pointed at the fake GitHub.
		Target: func(name string) (integration.AppTarget, error) {
			tgt, err := hub.AppTarget(name)
			if err != nil {
				return tgt, err
			}
			tgt.APIBase, tgt.Host, tgt.Client = gh.URL, ghURL.Hostname(), gh.Client()
			return tgt, nil
		},
		SaveCredential: func(ctx context.Context, integ, name, value string) error {
			_, err := hub.AddCredential(ctx, sec, integ, name, value, nil)
			return err
		},
		Secrets: sec, Store: st, Log: quiet,
		UIBase: func() (string, error) { return "http://127.0.0.1:8787", nil },
	})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = setup.Run(runCtx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	srv := New(service.New(service.Options{Store: st, Key: key, LogsDir: t.TempDir(), Log: quiet}), quiet)
	srv.IntegrationRoutes(integrationsvc.New(integrationsvc.Options{Hub: hub, Credentials: sec, GitHubApps: setup}))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	admin, hash, _ := crypto.NewToken()
	if _, err := st.CreateToken(ctx, "admin", hash, store.ScopeAdmin); err != nil {
		t.Fatal(err)
	}
	reader, rhash, _ := crypto.NewToken()
	if _, err := st.CreateToken(ctx, "reader", rhash, store.ScopeRead); err != nil {
		t.Fatal(err)
	}
	c := apiclient.New(hs.URL, admin)
	ro := apiclient.New(hs.URL, reader)

	if _, err := ro.BeginGitHubApp(ctx, "github", "", ""); err == nil {
		t.Fatal("a read token started a setup")
	}
	if _, err := c.BeginGitHubApp(ctx, "github", "not/an/org", ""); err == nil || !strings.Contains(err.Error(), "organisation") {
		t.Fatalf("bad org: %v", err)
	}
	if _, err := c.BeginGitHubApp(ctx, "gitlab", "", ""); err == nil || !strings.Contains(err.Error(), "no github-app auth") {
		t.Fatalf("gitlab: %v", err)
	}
	fl, err := c.BeginGitHubApp(ctx, "github", "acme", "")
	if err != nil || fl.Status != "pending" || fl.WebhookActive {
		t.Fatalf("%+v %v", fl, err)
	}
	if _, err := ro.GitHubAppFlow(ctx, fl.ID); err == nil {
		t.Fatal("a read token read the flow")
	}
	if _, err := c.GitHubAppFlow(ctx, "nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatal(err)
	}
	start, _ := url.Parse(fl.StartURL)
	state := start.Query().Get("state")
	get := func(path string) (int, string, http.Header) {
		t.Helper()
		resp, err := http.Get(hs.URL + path) //nolint:gosec,noctx // test server
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	code, body, hdr := get("/github-app/start?state=" + url.QueryEscape(state))
	if code != 200 || !strings.Contains(body, `action="https://github.com/organizations/acme/settings/apps/new?state=`) ||
		!strings.Contains(body, `name="manifest" value="{&#34;default_events`) || strings.Contains(body, "<script") {
		t.Fatalf("%d %s", code, body)
	}
	if csp := hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || hdr.Get("Cache-Control") != "no-store" || hdr.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers %v", hdr)
	}
	if code, body, _ := get("/github-app/start?state=forged"); code != 403 || !strings.Contains(body, "unknown, already used or expired") {
		t.Fatalf("forged start: %d %s", code, body)
	}
	if code, body, _ := get("/github-app/callback?state=forged&code=good-code"); code != 403 || !strings.Contains(body, "unknown, already used or expired") {
		t.Fatalf("forged callback: %d %s", code, body)
	}
	code, body, _ = get("/github-app/callback?state=" + url.QueryEscape(state) + "&code=good-code")
	if code != 200 || !strings.Contains(body, `href="https://github.com/apps/icaro-test/installations/new"`) || !strings.Contains(body, "webhook is inactive") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _, _ := get("/github-app/callback?state=" + url.QueryEscape(state) + "&code=good-code"); code != 403 {
		t.Fatalf("a reused state was accepted: %d", code)
	}
	got, err := c.GitHubAppFlow(ctx, fl.ID)
	if err != nil || got.Status != "done" || got.App.AppID != "4242" || got.App.InstallURL != "https://github.com/apps/icaro-test/installations/new" {
		t.Fatalf("%+v %v", got, err)
	}
	infos, _ := sec.List(ctx)
	bound := map[string]string{}
	for _, in := range infos {
		bound[in.Name] = strings.Join(in.Hosts, ",")
	}
	if bound["github.app_id"] != "api.github.com" || bound["github.app_private_key"] != "api.github.com" || len(infos) != 3 {
		t.Fatalf("credentials %v", bound)
	}
	if _, ok := bound["github.webhook_secret"]; !ok {
		t.Fatalf("no webhook secret: %v", bound)
	}
	for _, in := range infos {
		if v, _ := sec.Resolve(ctx, in.Name); v == "client-secret-not-kept" {
			t.Fatalf("client secret stored as %s", in.Name)
		}
	}

	// A code GitHub refuses fails the flow, and the page says why.
	fl2, _ := c.BeginGitHubApp(ctx, "github", "", "second")
	s2, _ := url.Parse(fl2.StartURL)
	if code, body, _ := get("/github-app/callback?state=" + url.QueryEscape(s2.Query().Get("state")) + "&code=bad-code"); code != 502 || !strings.Contains(body, "HTTP 404") {
		t.Fatalf("%d %s", code, body)
	}

	stat, err := ro.GitHubAppStatus(ctx, "github")
	if err != nil || stat.App == nil || stat.App.Slug != "icaro-test" || stat.Installations == nil {
		t.Fatalf("%+v %v", stat, err)
	}
	if _, err := c.UseGitHubApp(ctx, "github", "abc", "x"); err == nil || !strings.Contains(err.Error(), "not a number") {
		t.Fatal(err)
	}
	if _, err := ro.UseGitHubApp(ctx, "github", "1", "x"); err == nil {
		t.Fatal("a read token stored an App")
	}
}

// Without GitHub App setup the routes say why, and the pages refuse.
func TestGitHubAppRoutesUnavailable(t *testing.T) {
	f := newFull(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/integrations/github/github-app"},
		{"POST", "/api/v1/integrations/github/github-app"},
		{"PUT", "/api/v1/integrations/github/github-app"},
		{"GET", "/api/v1/github-app/flows/x"},
	} {
		var body any
		if c.method != "GET" {
			body = map[string]any{}
		}
		if code, out := f.call(c.method, c.path, body); code != http.StatusServiceUnavailable || !strings.Contains(out, "secret store") {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, out)
		}
	}
	if code, out := f.call("GET", "/github-app/start?state=x", nil); code != http.StatusForbidden || !strings.Contains(out, "Setup link not valid") {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := f.call("GET", "/github-app/callback?state=x&code=y", nil); code != http.StatusServiceUnavailable || !strings.Contains(out, "secret store") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := f.call("POST", "/api/v1/integrations/github/github-app", "not json"); code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", code)
	}
	if code, _ := f.call("PUT", "/api/v1/integrations/github/github-app", "not json"); code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", code)
	}
}
