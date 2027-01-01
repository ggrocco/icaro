package inject

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"icaro/internal/logs"
)

const (
	ghPlaceholder = TokenPrefix + "gh-G1.secret"
	ghToken       = "ghs_REALTOKEN0123456789abcdefghijklmnop" //nolint:gosec // a fake token the tests look for in responses
)

// fakeSteps knows one placeholder, for a step of profile "workflow" that
// may reach acme/app.
type fakeSteps struct {
	up       GitHubUpstream
	authErr  error
	tokenErr error
	upErr    error
	push     []string
	// scopes records each token asked for: "git" or "api".
	scopes chan string
}

func (f *fakeSteps) AuthorizeGitHub(_ context.Context, profile, token string) (GitHubGrant, error) {
	if f.authErr != nil {
		return GitHubGrant{}, f.authErr
	}
	if token != ghPlaceholder || profile != "workflow" {
		return GitHubGrant{}, fmt.Errorf("%w: unknown", ErrRefused)
	}
	return GitHubGrant{ID: "G1", RunID: "RUN1", StepID: "push", Attempt: 2, Repositories: []string{"Acme/App"}, Push: f.push}, nil
}

func (f *fakeSteps) GitHubToken(_ context.Context, g GitHubGrant, repo string, git bool) (string, error) {
	if f.tokenErr != nil {
		return "", f.tokenErr
	}
	if f.scopes != nil {
		scope := "api"
		if git {
			scope = "git"
		}
		f.scopes <- scope
	}
	return ghToken, nil
}

func (f *fakeSteps) GitHubUpstream(context.Context) (GitHubUpstream, error) { return f.up, f.upErr }

type ghRig struct {
	relay *httptest.Server
	got   chan seen
	steps *fakeSteps
	audit memAudit
}

func newGHRig(t *testing.T) *ghRig {
	t.Helper()
	got := make(chan seen, 8)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: string(b), header: r.Header.Clone()}
		w.Header().Set("X-Echo", r.Header.Get("Authorization"))
		w.Header().Set("Set-Cookie", "s=1")
		if strings.HasSuffix(r.URL.Path, "/echo") {
			_, _ = fmt.Fprintf(w, `{"token":"%s"}`, ghToken)
			return
		}
		if r.ContentLength < 0 {
			w.Header().Set("X-Chunked", "yes")
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)
	steps := &fakeSteps{up: GitHubUpstream{API: upstream.URL + "/api/v3", Git: upstream.URL, Transport: upstream.Client().Transport},
		push: []string{"icaro/*"}, scopes: make(chan string, 64)}
	audit := memAudit{ch: make(chan Entry, 64)}
	h := &Handler{Profile: "workflow", GitHub: steps, Audit: audit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	relay := httptest.NewServer(h)
	t.Cleanup(relay.Close)
	return &ghRig{relay: relay, got: got, steps: steps, audit: audit}
}

func (g *ghRig) do(t *testing.T, method, path string, body io.Reader, auth string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, g.relay.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Cookie", "c=1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func basic(pw string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+pw))
}

func TestGitHubRelayAPI(t *testing.T) {
	g := newGHRig(t)
	resp := g.do(t, http.MethodPost, "/github/api/repos/acme/app/issues?x=1", strings.NewReader(`{"title":"t"}`), "Bearer "+ghPlaceholder)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(b) != `{"ok":true}` {
		t.Fatal(resp.StatusCode, string(b))
	}
	s := <-g.got
	if s.method != http.MethodPost || s.path != "/api/v3/repos/acme/app/issues" || s.query != "x=1" || s.body != `{"title":"t"}` {
		t.Fatalf("%+v", s)
	}
	if s.header.Get("Authorization") != "Bearer "+ghToken || s.header.Get("Cookie") != "" {
		t.Fatalf("upstream headers %v", s.header)
	}
	if resp.Header.Get("X-Echo") != "" || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("the token and cookies never come back: %v", resp.Header)
	}
	e := <-g.audit.ch
	if e.Provider != "github" || e.Session != "RUN1" || e.Run != "RUN1" || e.Step != "push" || e.Attempt != 2 || e.Status != 200 || e.RequestBytes != 13 {
		t.Fatalf("%+v", e)
	}
	// "token <x>" works too, and the repository itself is in scope.
	resp = g.do(t, http.MethodGet, "/github/api/repos/ACME/app", nil, "token "+ghPlaceholder)
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	if s := <-g.got; s.path != "/api/v3/repos/ACME/app" {
		t.Fatal(s.path)
	}
}

func TestGitHubRelayFiltersToken(t *testing.T) {
	g := newGHRig(t)
	resp := g.do(t, http.MethodGet, "/github/api/repos/acme/app/echo", nil, "Bearer "+ghPlaceholder)
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(b), ghToken) || !strings.Contains(string(b), logs.Redacted) {
		t.Fatal(string(b))
	}
}

func TestGitHubRelayGit(t *testing.T) {
	g := newGHRig(t)
	resp := g.do(t, http.MethodGet, "/github/git/acme/app/info/refs?service=git-upload-pack", nil, basic(ghPlaceholder))
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	s := <-g.got
	if s.path != "/Acme/App.git/info/refs" || s.query != "service=git-upload-pack" || s.header.Get("Authorization") != basic(ghToken) {
		t.Fatalf("%+v", s)
	}
	if sc := <-g.steps.scopes; sc != "git" {
		t.Fatal("git gets the git token:", sc)
	}
	// A push of unknown length to an allowed branch is streamed upstream
	// as it comes, its command list and pack exactly as sent.
	head := pushHead("refs/heads/icaro/issue-7")
	pack := bytes.Repeat([]byte("p"), 1<<16)
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(head)
		_, _ = pw.Write(pack)
		_ = pw.Close()
	}()
	resp = g.do(t, http.MethodPost, "/github/git/acme/app.git/git-receive-pack", pr, "Bearer "+ghPlaceholder)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Chunked") != "yes" {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	if s := <-g.got; s.path != "/Acme/App.git/git-receive-pack" || s.body != string(head)+string(pack) {
		t.Fatal(s.path, len(s.body))
	}
	if sc := <-g.steps.scopes; sc != "git" {
		t.Fatal(sc)
	}
	// The API gets the API token.
	_ = g.do(t, http.MethodGet, "/github/api/repos/acme/app", nil, "Bearer "+ghPlaceholder)
	<-g.got
	if sc := <-g.steps.scopes; sc != "api" {
		t.Fatal("the API gets the API token:", sc)
	}
}

// pushHead is a receive-pack command list updating refs, as git sends it.
func pushHead(refs ...string) []byte {
	var b bytes.Buffer
	for i, r := range refs {
		line := oidA + " " + oidB + " " + r
		if i == 0 {
			line += "\x00report-status side-band-64k agent=git/2"
		}
		b.Write(pktLine(line + "\n"))
	}
	b.WriteString("0000")
	return b.Bytes()
}

func TestGitHubRelayPushPolicy(t *testing.T) {
	g := newGHRig(t)
	post := func(body []byte, hdr ...string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, g.relay.URL+"/github/git/acme/app/git-receive-pack", bytes.NewReader(body))
		req.Header.Set("Authorization", basic(ghPlaceholder))
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	del := []byte(string(pktLine(oidA+" "+zero+" refs/heads/icaro/old\x00report-status\n")) + "0000")
	for _, tc := range []struct {
		name string
		body []byte
		want []string
	}{
		{"default branch", pushHead("refs/heads/icaro/x", "refs/heads/main"), []string{"ng refs/heads/main branch main is not in this step's push list", "ng refs/heads/icaro/x push refused"}},
		{"tag", pushHead("refs/tags/v1"), []string{"ng refs/tags/v1 this step may not push tags"}},
		{"delete", del, []string{"ng refs/heads/icaro/old this step may not delete branches"}},
		{"bare prefix", pushHead("refs/heads/icaro/"), []string{"ng refs/heads/icaro/ invalid ref name"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := post(append(tc.body, "PACK"...))
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-git-receive-pack-result" {
				t.Fatal(resp.StatusCode, body)
			}
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Fatalf("want %q in %q", w, body)
				}
			}
			e := <-g.audit.ch
			if !strings.HasPrefix(e.Error, "push refused: ") || e.Step != "push" {
				t.Fatalf("%+v", e)
			}
		})
	}
	// Refused before the pack is read: nothing reaches GitHub, and no
	// token is minted.
	for _, tc := range []struct {
		name string
		body []byte
		hdr  []string
		want string
	}{
		{"no report-status", []byte(string(pktLine(oidA+" "+oidB+" refs/heads/main\n")) + "0000"), nil, "push refused"},
		{"compressed", pushHead("refs/heads/icaro/x"), []string{"Content-Encoding", "gzip"}, "content encoding"},
		{"malformed", []byte("zzzz"), nil, "malformed git push"},
		{"truncated", []byte("00"), nil, "malformed git push"},
		{"signed", []byte(string(pktLine("push-cert\x00report-status\n")) + "0000"), nil, "signed pushes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := post(tc.body, tc.hdr...)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, tc.want) {
				t.Fatal(resp.StatusCode, body)
			}
			<-g.audit.ch
		})
	}
	g.steps.push = nil
	if resp, body := post(pushHead("refs/heads/icaro/x")); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "may not push") {
		t.Fatal(resp.StatusCode, body)
	}
	<-g.audit.ch
	g.steps.push = []string{"*"}
	if resp, body := post(pushHead("refs/heads/icaro/x")); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "push list is not valid") {
		t.Fatal(resp.StatusCode, body)
	}
	select {
	case s := <-g.got:
		t.Fatalf("a refused push reaches GitHub: %+v", s)
	case sc := <-g.steps.scopes:
		t.Fatal("a refused push mints a token:", sc)
	default:
	}
}

func TestGitHubRelayRefuses(t *testing.T) {
	g := newGHRig(t)
	cases := []struct {
		name, method, path, auth string
		status                   int
	}{
		{"no token", http.MethodGet, "/github/api/repos/acme/app", "", http.StatusUnauthorized},
		{"wrong token", http.MethodGet, "/github/api/repos/acme/app", "Bearer nope", http.StatusUnauthorized},
		{"bad basic", http.MethodGet, "/github/api/repos/acme/app", "Basic !!", http.StatusUnauthorized},
		{"basic without colon", http.MethodGet, "/github/api/repos/acme/app", "Basic " + base64.StdEncoding.EncodeToString([]byte("x")), http.StatusUnauthorized},
		{"other repo", http.MethodGet, "/github/api/repos/acme/other", "Bearer " + ghPlaceholder, http.StatusForbidden},
		{"outside repos", http.MethodGet, "/github/api/user", "Bearer " + ghPlaceholder, http.StatusForbidden},
		{"graphql", http.MethodPost, "/github/api/graphql", "Bearer " + ghPlaceholder, http.StatusForbidden},
		{"owner only", http.MethodGet, "/github/api/repos/acme", "Bearer " + ghPlaceholder, http.StatusForbidden},
		{"dot segment", http.MethodGet, "/github/api/repos/acme/app/../other", "Bearer " + ghPlaceholder, http.StatusForbidden},
		{"git other repo", http.MethodGet, "/github/git/acme/other.git/info/refs?service=git-upload-pack", basic(ghPlaceholder), http.StatusForbidden},
		{"git bad service", http.MethodGet, "/github/git/acme/app/info/refs?service=x", basic(ghPlaceholder), http.StatusForbidden},
		{"git get pack", http.MethodGet, "/github/git/acme/app/git-upload-pack", basic(ghPlaceholder), http.StatusForbidden},
		{"git short", http.MethodGet, "/github/git/acme", basic(ghPlaceholder), http.StatusForbidden},
		{"git raw file", http.MethodGet, "/github/git/acme/app/HEAD", basic(ghPlaceholder), http.StatusForbidden},
		{"unknown kind", http.MethodGet, "/github/x/acme/app", "Bearer " + ghPlaceholder, http.StatusForbidden},
		{"encoded", http.MethodGet, "/github/api/repos/acme/app%2Fx", "Bearer " + ghPlaceholder, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := g.do(t, tc.method, tc.path, nil, tc.auth)
			if resp.StatusCode != tc.status {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("%d %s", resp.StatusCode, b)
			}
			if tc.status == http.StatusUnauthorized && strings.HasPrefix(tc.path, "/github/git/") != (resp.Header.Get("WWW-Authenticate") != "") {
				t.Fatal("git gets a Basic challenge, the API does not")
			}
		})
	}
	select {
	case s := <-g.got:
		t.Fatalf("nothing refused reaches GitHub: %+v", s)
	default:
	}
	resp := g.do(t, http.MethodGet, "/github/git/acme/app/info/refs?service=git-upload-pack", nil, "")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Basic realm="icaro"` {
		t.Fatal(resp.StatusCode, resp.Header)
	}
}

func TestGitHubRelayFailures(t *testing.T) {
	g := newGHRig(t)
	auth := "Bearer " + ghPlaceholder
	path := "/github/api/repos/acme/app"

	g.steps.authErr = errors.New("db down")
	if resp := g.do(t, http.MethodGet, path, nil, auth); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatal(resp.StatusCode)
	}
	g.steps.authErr = nil

	g.steps.upErr = errors.New("no github integration")
	if resp := g.do(t, http.MethodGet, path, nil, auth); resp.StatusCode != http.StatusBadGateway {
		t.Fatal(resp.StatusCode)
	}
	g.steps.upErr = nil

	g.steps.tokenErr = errors.New("the GitHub App is not installed on Acme/App")
	resp := g.do(t, http.MethodGet, path, nil, auth)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), "not installed") {
		t.Fatal(resp.StatusCode, string(b))
	}
	g.steps.tokenErr = nil

	up := g.steps.up
	g.steps.up.API = "http://api.example"
	if resp := g.do(t, http.MethodGet, path, nil, auth); resp.StatusCode != http.StatusBadGateway {
		t.Fatal("plain http upstream:", resp.StatusCode)
	}
	g.steps.up = GitHubUpstream{API: "https://127.0.0.1:1", Git: up.Git}
	if resp := g.do(t, http.MethodGet, path, nil, auth); resp.StatusCode != http.StatusBadGateway {
		t.Fatal("unreachable:", resp.StatusCode)
	}
	g.steps.up = up

	req, _ := http.NewRequest(http.MethodPost, g.relay.URL+path+"/issues", strings.NewReader("x"))
	req.Header.Set("Authorization", auth)
	req.ContentLength = DefaultMaxBody + 1
	req.Body = io.NopCloser(strings.NewReader("x"))
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatal(resp.StatusCode)
		}
	}

	off := httptest.NewServer(&Handler{Profile: "workflow"})
	defer off.Close()
	resp2, err := http.Get(off.URL + "/github/api/repos/acme/app")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatal("without step access, 404:", resp2.StatusCode)
	}
}

func TestGitHubRelayBodyCap(t *testing.T) {
	g := newGHRig(t)
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(bytes.Repeat([]byte("x"), DefaultMaxBody+10))
		_ = pw.Close()
	}()
	resp := g.do(t, http.MethodPost, "/github/api/repos/acme/app/issues", pr, "Bearer "+ghPlaceholder)
	if resp.StatusCode != http.StatusRequestEntityTooLarge && resp.StatusCode != http.StatusBadGateway {
		t.Fatal(resp.StatusCode)
	}
}

func TestNarrowGitHub(t *testing.T) {
	g := GitHubGrant{Repositories: []string{"acme/app"}}
	tgt, err := narrowGitHub(g, http.MethodHead, "/github/git/acme/APP.git/info/refs", "service=git-receive-pack")
	if err != nil || !tgt.git || tgt.path != "/acme/app.git/info/refs" {
		t.Fatal(tgt, err)
	}
	if _, err := narrowGitHub(g, http.MethodGet, `/github/api/repos/acme/app\x`, ""); err == nil {
		t.Fatal("backslash")
	}
	if _, ok := grantRepo(g, "", "app"); ok {
		t.Fatal("empty owner")
	}
	if isGitHub("/githubx") || !isGitHub("/github") {
		t.Fatal("isGitHub")
	}
}
