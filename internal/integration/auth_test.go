package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"icaro/internal/expr"
	"icaro/internal/workflow"
)

const appForgeManifest = `version: 1
name: forge
hosts: [api.beta.dev]
config:
  base_url: { default: "https://api.beta.dev" }
auth:
  app: { kind: github-app }
  token: { kind: bearer, credential: token }
actions:
  comment:
    inputs:
      repo: { type: string, required: true }
      opt: { type: string }
    request:
      method: POST
      url: "https://api.beta.dev/repos/${{ input.repo }}/comments"
      auth: [app, token]
      body: { json: { body: hi } }
    app:
      repository: "${{ input.repo }}"
      permissions: { issues: write }
    outputs:
      echo: "${{ response.body.echo }}"
  odd:
    inputs:
      opt: { type: string }
    request:
      method: GET
      url: "https://api.beta.dev/odd"
      auth: app
    app:
      repository: "${{ input.opt }}"
      permissions: { metadata: read }
`

// fakeApps hands out tok1, tok2, ... and records what it was asked.
type fakeApps struct {
	reqs    []AppTokenRequest
	forgot  int
	n       int
	failAt  int
	lastTok string
}

func (f *fakeApps) Token(_ context.Context, r AppTokenRequest) (string, error) {
	f.reqs = append(f.reqs, r)
	f.n++
	if f.n == f.failAt {
		return "", errors.New("mint refused")
	}
	f.lastTok = "ghs_tok" + strings.Repeat("x", 20) + strconv.Itoa(f.n)
	return f.lastTok, nil
}

func (f *fakeApps) Forget(context.Context, AppTokenRequest) { f.forgot++ }

func appForgeFixture(t *testing.T) (*execFixture, *fakeApps) {
	t.Helper()
	f := newExecFixtureWith(t, map[string]string{"forge": appForgeManifest})
	apps := &fakeApps{}
	f.exec.Apps = apps
	return f, apps
}

func TestAuthListFallsBackToToken(t *testing.T) {
	f, apps := appForgeFixture(t)
	ctx := context.Background()
	f.respond = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"echo":"ok"}`)) }

	_, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"})
	if err == nil || !strings.Contains(err.Error(), "no credentials for app or token: add forge.app_id and forge.app_private_key, or forge.token") {
		t.Fatalf("with neither configured: %v", err)
	}
	if err := f.secrets.Set(ctx, "forge.token", "pat-123456789", []string{"api.beta.dev"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err != nil {
		t.Fatal(err)
	}
	if req := <-f.last; req.Header.Get("Authorization") != "Bearer pat-123456789" || len(apps.reqs) != 0 {
		t.Fatalf("only a PAT: %v %v", req.Header, apps.reqs)
	}
}

func TestAuthListPrefersTheApp(t *testing.T) {
	f, apps := appForgeFixture(t)
	ctx := context.Background()
	for name, v := range map[string]string{"forge.token": "pat-123456789", "forge.app_id": "77"} {
		if err := f.secrets.Set(ctx, name, v, []string{"api.beta.dev"}); err != nil {
			t.Fatal(err)
		}
	}
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		// A provider that echoes the token back gets it redacted.
		_, _ = w.Write([]byte(`{"echo":"` + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + `"}`)) //nolint:gosec // test server echoes its own fake token
	}
	tctx := workflow.WithTrigger(ctx, map[string]any{"installation_id": float64(42)})
	out, err := f.exec.Execute(tctx, "forge.comment", map[string]any{"repo": "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	req := <-f.last
	if req.Header.Get("Authorization") != "Bearer "+apps.lastTok {
		t.Fatal(req.Header)
	}
	if out["echo"] == apps.lastTok || strings.Contains(out["echo"].(string), "ghs_tok") {
		t.Fatalf("the minted token is redacted from outputs: %v", out)
	}
	r := apps.reqs[0]
	if r.Integration != "forge" || r.Host != "api.beta.dev" || r.APIBase != "https://api.beta.dev" || r.Installation != 42 ||
		r.Repository != "acme/app" || r.Permissions["issues"] != "write" || r.Client == nil {
		t.Fatalf("%+v", r)
	}
}

func TestAppAuthRemintsOnceAfter401(t *testing.T) {
	f, apps := appForgeFixture(t)
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "forge.app_id", "77", []string{"api.beta.dev"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.respond = func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"echo":"ok"}`))
	}
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err != nil {
		t.Fatal(err)
	}
	first, second := <-f.last, <-f.last
	if apps.forgot != 1 || first.Header.Get("Authorization") == second.Header.Get("Authorization") || second.Header.Get("Authorization") != "Bearer "+apps.lastTok {
		t.Fatalf("forgot %d, %v then %v", apps.forgot, first.Header, second.Header)
	}

	// A second 401 is the answer.
	f.respond = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
	_, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"})
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Status != 401 {
		t.Fatal(err)
	}
	<-f.last
	<-f.last

	// A re-mint that fails ends the call.
	apps.failAt = apps.n + 2
	_, err = f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"})
	if err == nil || !strings.Contains(err.Error(), "github app token: mint refused") {
		t.Fatal(err)
	}
	<-f.last
}

func TestAppAuthErrors(t *testing.T) {
	f, apps := appForgeFixture(t)
	ctx := context.Background()
	f.respond = func(w http.ResponseWriter, r *http.Request) {}

	// app_id bound to another host: an error, not a fall back to the PAT.
	if err := f.secrets.Set(ctx, "forge.app_id", "77", []string{"other.example"}); err != nil {
		t.Fatal(err)
	}
	if err := f.secrets.Set(ctx, "forge.token", "pat-123456789", []string{"api.beta.dev"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err == nil || !strings.Contains(err.Error(), "credential forge.app_id") {
		t.Fatal(err)
	}
	if err := f.secrets.Set(ctx, "forge.app_id", "77", []string{"api.beta.dev"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		ref  string
		in   map[string]any
		want string
	}{
		{"forge.comment", map[string]any{"repo": "acme"}, `app repository "acme" is not owner/name`},
		{"forge.odd", map[string]any{}, "render app repository"},
	}
	for _, c := range cases {
		if _, err := f.exec.Execute(ctx, c.ref, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.ref, err)
		}
	}
	apps.failAt = apps.n + 1
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err == nil || !strings.Contains(err.Error(), "mint refused") {
		t.Fatal(err)
	}
	f.exec.Apps = nil
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatal(err)
	}
	f.exec.Secrets = nil
	if _, err := f.exec.Execute(ctx, "forge.odd", map[string]any{}); err == nil || !strings.Contains(err.Error(), "no secret store") {
		t.Fatal(err)
	}
}

// testAppKeyPEM is a throwaway RSA key in GitHub's PKCS#1 PEM form.
var testAppKeyPEM = func() string {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}()

func TestParseAppPrivateKey(t *testing.T) {
	if _, err := ParseAppPrivateKey(testAppKeyPEM); err != nil {
		t.Fatal(err)
	}
	k, _ := ParseAppPrivateKey(testAppKeyPEM)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	if _, err := ParseAppPrivateKey(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))); err != nil {
		t.Fatal("PKCS#8:", err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ = x509.MarshalPKCS8PrivateKey(ec)
	if _, err := ParseAppPrivateKey(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))); err == nil || err.Error() != "not an RSA private key" {
		t.Fatal(err)
	}
	if _, err := ParseAppPrivateKey("x"); err == nil {
		t.Fatal("not PEM")
	}
}

func TestAuthListJSON(t *testing.T) {
	var m struct {
		A AuthList `json:"a"`
	}
	for src, want := range map[string]string{`{"a":"x"}`: "[x]", `{"a":""}`: "[]", `{"a":["x","y"]}`: "[x y]"} {
		if err := json.Unmarshal([]byte(src), &m); err != nil || len(m.A) != len(strings.Fields(strings.Trim(want, "[]"))) {
			t.Fatal(src, m.A, err)
		}
	}
	if err := json.Unmarshal([]byte(`{"a":3}`), &m); err == nil {
		t.Fatal("a number is no auth")
	}
	for l, want := range map[string]string{"one": `"x"`, "two": `["x","y"]`} {
		in := AuthList{"x"}
		if l == "two" {
			in = AuthList{"x", "y"}
		}
		if b, _ := json.Marshal(in); string(b) != want {
			t.Fatal(string(b))
		}
	}
}

func TestAuthHelpers(t *testing.T) {
	for v, want := range map[any]int64{float64(5): 5, int64(6): 6, 7: 7, "8": 8, "x": 0, float64(-1): 0, nil: 0, true: 0} {
		if got := installationOf(map[string]any{"installation_id": v}); got != want {
			t.Errorf("%v: %d", v, got)
		}
	}
	for repo, ok := range map[string]bool{"acme/app": true, "a-b/c_d.e": true, "acme": false, "a/b/c": false, "/b": false, "a/": false,
		"a/..": false, "../b": false, "a/.": false, "a b/c": false, strings.Repeat("a", 101) + "/b": false} {
		if ValidRepo(repo) != ok {
			t.Errorf("%q", repo)
		}
	}
	u, _ := url.Parse("https://ghe.example/api/v3/repos")
	for base, want := range map[string]string{
		"https://ghe.example/api/v3/": "https://ghe.example/api/v3",
		"https://other.example/api":   "https://ghe.example",
		"":                            "https://ghe.example",
		"http://ghe.example/api":      "https://ghe.example",
	} {
		if got := apiBase(expr.Env{"config": map[string]any{"base_url": base}}, u, "ghe.example"); got != want {
			t.Errorf("%q: %q", base, got)
		}
	}
}

func TestValidateAppAuth(t *testing.T) {
	base := func(auth, action string) string {
		return "version: 1\nname: forge\nhosts: [api.beta.dev]\nauth:\n" + auth + "actions:\n  aa:\n    inputs: { repo: { type: string } }\n" + action
	}
	appAuth := "  app: { kind: github-app }\n  token: { kind: bearer, credential: token }\n"
	req := func(auth string) string {
		return "    request: { method: GET, url: \"https://api.beta.dev/x\", auth: " + auth + " }\n"
	}
	cases := []struct {
		name, src, path, want string
	}{
		{"credential", base("  app: { kind: github-app, credential: k }\n", req("app")+"    app: { repository: a/b, permissions: { issues: read } }\n"), "/auth/app/credential", "names no credential"},
		{"no app block", base(appAuth, req("[app, token]")), "/actions/aa/app", "needs an app block"},
		{"stray app block", base(appAuth, req("token")+"    app: { repository: a/b, permissions: { issues: read } }\n"), "/actions/aa/app", "does not list"},
		{"twice", base(appAuth, req("[token, token]")), "/actions/aa/request/auth/1", "listed twice"},
		{"unknown in list", base(appAuth, req("[app, tokn]")+"    app: { repository: a/b, permissions: { issues: read } }\n"), "/actions/aa/request/auth/1", `unknown auth "tokn"`},
		{"empty repository", base(appAuth, req("app")+"    app: { repository: \" \", permissions: { issues: read } }\n"), "/actions/aa/app/repository", "repository is required"},
		{"bad template", base(appAuth, req("app")+"    app: { repository: \"${{ input.rep }}\", permissions: { issues: read } }\n"), "/actions/aa/app/repository", "input.rep"},
		{"no permissions", base(appAuth, req("app")+"    app: { repository: a/b, permissions: {} }\n"), "/actions/aa/app/permissions", "permissions are required"},
		{"unknown permission", base(appAuth, req("app")+"    app: { repository: a/b, permissions: { isues: read } }\n"), "/actions/aa/app/permissions/isues", "not a GitHub App permission"},
	}
	for _, c := range cases {
		_, issues, err := Parse([]byte(c.src))
		if err != nil {
			t.Fatal(c.name, err)
		}
		found := false
		for _, is := range issues {
			found = found || (is.Path == c.path && strings.Contains(is.Message, c.want))
		}
		if !found {
			t.Errorf("%s: %v", c.name, issues)
		}
	}
	// The schema allows only read and write; Validate says so too.
	m := &Manifest{Name: "forge", Hosts: []string{"api.beta.dev"}, Auth: map[string]AuthRef{"app": {Kind: AuthGitHubApp}}, Actions: map[string]Action{
		"a": {Request: Request{Method: "GET", URL: "https://api.beta.dev/y", Auth: AuthList{"app"}}, App: &ActionApp{Repository: "a/b", Permissions: map[string]string{"issues": "admin"}}},
	}}
	if is := m.Validate(); len(is) != 1 || !strings.Contains(is[0].Message, "read or write") {
		t.Fatal(is)
	}
	if _, issues, _ := Parse([]byte(appForgeManifest)); len(issues) != 0 {
		t.Fatal(issues)
	}
}

func TestSummarizeAppAuth(t *testing.T) {
	m, issues, err := Parse([]byte(appForgeManifest))
	if err != nil || len(issues) != 0 {
		t.Fatal(issues, err)
	}
	s := Summarize(m)
	if s.Auth[0] != "app: github-app (credentials forge.app_id, forge.app_private_key; permissions issues:write, metadata:read)" {
		t.Fatal(s.Auth)
	}
	m.Actions["comment"].App.Permissions["metadata"] = "write"
	m.Actions["odd"].App.Permissions["issues"] = "read"
	if s := Summarize(m); !strings.Contains(s.Auth[0], "issues:write, metadata:write") {
		t.Fatalf("the highest level asked wins: %v", s.Auth)
	}
}

// A pack's github-app auth reaches only its own integration's app_*
// credentials, and a host outside their binding mints nothing.
func TestAppAuthStaysInItsIntegration(t *testing.T) {
	f, apps := appForgeFixture(t)
	ctx := context.Background()
	f.respond = func(w http.ResponseWriter, r *http.Request) {}
	for _, name := range []string{"github.app_id", "github.app_private_key"} {
		if err := f.secrets.Set(ctx, name, "77", []string{"api.beta.dev"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err == nil || !strings.Contains(err.Error(), "forge.app_id") || len(apps.reqs) != 0 {
		t.Fatalf("github's App credentials served forge: %v %v", err, apps.reqs)
	}
	if err := f.secrets.Set(ctx, "forge.app_id", "77", []string{"other.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec.Execute(ctx, "forge.comment", map[string]any{"repo": "acme/app"}); err == nil || len(apps.reqs) != 0 {
		t.Fatalf("a host outside the binding minted a token: %v %v", err, apps.reqs)
	}
}
