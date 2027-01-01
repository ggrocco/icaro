//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi" //nolint:gosec // the fake GitHub runs git http-backend; Go is far past the Httpoxy fix
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"icaro/internal/container"
)

// FactoryAgentImage is the claude profile of the software factory's
// end-to-end test: git and testdata/factory-agent/claude.
const FactoryAgentImage = "icaro-e2e-factory-agent:dev"

// The factory test's repository and issue.
const (
	factoryRepo  = "acme/app"
	factoryIssue = 7
)

// github is a fake GitHub over TLS for the software factory (ADR 0063):
// the forge's App authentication and installation tokens, git smart
// HTTP through git-http-backend for the installation tokens it minted,
// and the issue, label, comment and pull request endpoints the factory's
// actions call, keeping what GitHub keeps.
type github struct {
	*forge
	root   string // bare repositories, <owner>/<name>.git
	caFile string // the server's certificate, for the daemon to trust

	mu       sync.Mutex
	labels   map[int][]string
	comments map[int][]string
	pulls    []fakePull
	refused  int // requests refused for their credentials
}

// fakePull is a pull request as GitHub keeps it.
type fakePull struct {
	Number           int
	Title, Body      string
	Head, Base       string
	HeadSHA, BaseSHA string
}

func newGitHub(t *testing.T) *github {
	t.Helper()
	g := &github{forge: forgeState(t), root: t.TempDir(), labels: map[int][]string{}, comments: map[int][]string{}}
	srv := httptest.NewTLSServer(g)
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	g.caFile = filepath.Join(t.TempDir(), "ca.pem")
	writeFile(t, g.caFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	return g
}

// seed creates a repository with one commit on main.
func (g *github) seed(full string) {
	g.t.Helper()
	work := filepath.Join(g.t.TempDir(), "seed")
	bare := filepath.Join(g.root, full+".git")
	writeFile(g.t, filepath.Join(work, "README.md"), "app\n")
	git(g.t, work, "init", "-q", "-b", "main")
	git(g.t, work, "add", "-A")
	git(g.t, work, "-c", "user.email=e2e@icaro", "-c", "user.name=e2e", "commit", "-qm", "init")
	git(g.t, work, "clone", "-q", "--bare", work, bare)
	git(g.t, bare, "config", "http.receivepack", "true")
}

// rev resolves a ref of a repository, "" if it does not exist.
func (g *github) rev(full, ref string) string {
	g.t.Helper()
	out, err := command("git", "-C", filepath.Join(g.root, full+".git"), "rev-parse", "--verify", "-q", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// show reads a file at a ref of a repository.
func (g *github) show(full, ref, file string) string {
	g.t.Helper()
	out, err := command("git", "-C", filepath.Join(g.root, full+".git"), "show", ref+":"+file).Output()
	if err != nil {
		g.t.Fatalf("git show %s:%s: %v", ref, file, err)
	}
	return string(out)
}

func (g *github) state(n int) (labels, comments []string, pulls []fakePull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.labels[n]), slices.Clone(g.comments[n]), slices.Clone(g.pulls)
}

func (g *github) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) >= 3 && strings.HasSuffix(parts[1], ".git"):
		g.serveGit(w, r)
	case len(parts) >= 4 && parts[0] == "repos" && (parts[3] == "issues" || parts[3] == "pulls"):
		g.serveIssues(w, r, parts)
	default:
		g.serve(w, r) // the App's endpoints
	}
}

// serveGit is git smart HTTP, as github.com serves it to an installation
// token: x-access-token and the token as Basic credentials.
func (g *github) serveGit(w http.ResponseWriter, r *http.Request) {
	if u, p, ok := r.BasicAuth(); !ok || u != "x-access-token" || !g.minted(p) {
		g.mu.Lock()
		g.refused++
		g.mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "Invalid username or token.", http.StatusUnauthorized)
		return
	}
	// git-http-backend under Go's CGI handler needs a CONTENT_LENGTH;
	// git sends a large push chunked.
	if r.ContentLength < 0 {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(strings.NewReader(string(body))), int64(len(body)), nil
	}
	bin, err := exec.LookPath("git")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h := &cgi.Handler{Path: bin, Args: []string{"http-backend"}, Env: []string{
		"GIT_PROJECT_ROOT=" + g.root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x-access-token",
		"PATH=" + os.Getenv("PATH"), "HOME=" + g.root,
	}}
	h.ServeHTTP(w, r)
}

// serveIssues answers the issue, label, comment and pull request calls
// of the factory's actions, for an installation token.
func (g *github) serveIssues(w http.ResponseWriter, r *http.Request, parts []string) {
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if !g.minted(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
		g.mu.Lock()
		g.refused++
		g.mu.Unlock()
		answer(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		return
	}
	var in map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		if err := json.Unmarshal(b, &in); err != nil {
			answer(http.StatusBadRequest, map[string]string{"message": "Problems parsing JSON"})
			return
		}
	}
	full := parts[1] + "/" + parts[2]
	if full != factoryRepo {
		answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	labelList := func(n int) []map[string]any {
		out := []map[string]any{}
		for _, l := range g.labels[n] {
			out = append(out, map[string]any{"name": l})
		}
		return out
	}
	if parts[3] == "pulls" && len(parts) == 4 && r.Method == http.MethodPost {
		head, _ := in["head"].(string)
		base, _ := in["base"].(string)
		hs, bs := g.rev(full, "refs/heads/"+head), g.rev(full, "refs/heads/"+base)
		if hs == "" || bs == "" {
			answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
			return
		}
		title, _ := in["title"].(string)
		body, _ := in["body"].(string)
		n := 100 + len(g.pulls)
		g.pulls = append(g.pulls, fakePull{Number: n, Title: title, Body: body, Head: head, Base: base, HeadSHA: hs, BaseSHA: bs})
		answer(http.StatusCreated, map[string]any{"number": n, "html_url": fmt.Sprintf("https://github.test/%s/pull/%d", full, n)})
		return
	}
	n, err := strconv.Atoi(parts[len(parts)-1])
	if len(parts) > 5 {
		n, err = strconv.Atoi(parts[4])
	}
	if parts[3] != "issues" || len(parts) < 5 || err != nil || n != factoryIssue {
		answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	switch {
	case len(parts) == 5 && r.Method == http.MethodGet:
		answer(http.StatusOK, map[string]any{"number": n, "title": "Add dark mode", "body": "Please add a dark theme.",
			"state": "open", "user": map[string]any{"login": "ana"}, "labels": labelList(n),
			"html_url": fmt.Sprintf("https://github.test/%s/issues/%d", full, n)})
	case len(parts) == 6 && parts[5] == "comments" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, c := range g.comments[n] {
			out = append(out, map[string]any{"body": c, "user": map[string]any{"login": "icaro[bot]"}, "author_association": "NONE"})
		}
		answer(http.StatusOK, out)
	case len(parts) == 6 && parts[5] == "comments" && r.Method == http.MethodPost:
		body, _ := in["body"].(string)
		g.comments[n] = append(g.comments[n], body)
		answer(http.StatusCreated, map[string]any{"id": len(g.comments[n]), "body": body,
			"html_url": fmt.Sprintf("https://github.test/%s/issues/%d#issuecomment-%d", full, n, len(g.comments[n]))})
	case len(parts) == 6 && parts[5] == "labels" && r.Method == http.MethodPost:
		add, _ := in["labels"].([]any)
		for _, l := range add {
			if s, _ := l.(string); s != "" && !slices.Contains(g.labels[n], s) {
				g.labels[n] = append(g.labels[n], s)
			}
		}
		answer(http.StatusOK, labelList(n))
	case len(parts) == 7 && parts[5] == "labels" && r.Method == http.MethodDelete:
		i := slices.Index(g.labels[n], parts[6])
		if i < 0 {
			answer(http.StatusNotFound, map[string]string{"message": "Label does not exist"})
			return
		}
		g.labels[n] = slices.Delete(g.labels[n], i, i+1)
		answer(http.StatusOK, labelList(n))
	default:
		answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

// label adds a label to the issue as a person does, and returns the
// issues.labeled payload GitHub sends for it.
func (g *github) label(name string) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.labels[factoryIssue], name) {
		g.labels[factoryIssue] = append(g.labels[factoryIssue], name)
	}
	var labels []map[string]any
	for _, l := range g.labels[factoryIssue] {
		labels = append(labels, map[string]any{"name": l})
	}
	return map[string]any{
		"action": "labeled",
		"issue": map[string]any{"number": factoryIssue, "title": "Add dark mode", "body": "Please add a dark theme.",
			"state": "open", "author_association": "NONE", "user": map[string]any{"login": "ana"}, "labels": labels,
			"html_url": "https://github.test/" + factoryRepo + "/issues/" + strconv.Itoa(factoryIssue)},
		"label":        map[string]any{"name": name},
		"repository":   map[string]any{"full_name": factoryRepo, "default_branch": "main"},
		"sender":       map[string]any{"login": "maintainer", "type": "User"},
		"installation": map[string]any{"id": forgeInstall},
	}
}

// buildFactoryAgent builds FactoryAgentImage.
func buildFactoryAgent(t *testing.T) {
	t.Helper()
	ctxDir := t.TempDir()
	for _, f := range []string{"Dockerfile", "claude"} {
		b, err := os.ReadFile(filepath.Join("testdata", "factory-agent", f))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(ctxDir, f), string(b))
	}
	if err := os.Chmod(filepath.Join(ctxDir, "claude"), 0o755); err != nil { //nolint:gosec // an executable in the image
		t.Fatal(err)
	}
	if out, err := command("docker", "build", "-q", "-t", FactoryAgentImage, ctxDir).CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v\n%s", err, out)
	}
}

// factoryWorkflow reads an example of examples/factory with its
// repository URLs pointed at the fake GitHub.
func factoryWorkflow(t *testing.T, name, web string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "factory", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "https://github.com/", web+"/")
}

// TestFactoryIssueToPullRequest is Phase 28's end-to-end run of the
// software factory (ADR 0063): the real factory-plan and
// factory-implement workflows, a fake GitHub (webhooks in; REST and git
// smart HTTP out, over TLS) and a fake agent CLI. A person's icaro:triage
// label gets a plan posted on the issue; their icaro:ready label gets the
// change pushed to icaro/issue-7 through the relay, with a push to main
// refused, and a pull request that closes the issue.
func TestFactoryIssueToPullRequest(t *testing.T) {
	h := newHarness(t)
	buildFactoryAgent(t)
	gh := newGitHub(t)
	gh.seed(factoryRepo)
	mainSHA := gh.rev(factoryRepo, "refs/heads/main")

	cfg := filepath.Join(h.home, "config", "icaro.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.Replace(string(b), "profiles:\n", `profiles:
  claude:
    agent: claude
    image: `+FactoryAgentImage+`
    egress: []
`, 1)
	writeFile(t, cfg, base+`limits:
  timeout: 2h
workflows:
  agent_profiles: [claude]
integrations:
  github:
    base_url: `+gh.URL+`
    allow_private: true
    step_permissions: { contents: write, metadata: read }
`)
	// The daemon, and git in it, trust the fake GitHub's certificate.
	h.env = append(h.env, "SSL_CERT_FILE="+gh.caFile, "GIT_SSL_CAINFO="+gh.caFile)
	t.Cleanup(func() {
		ns := container.Namespace(h.home)
		for _, p := range []string{"workflow", "claude"} {
			_ = command("docker", "network", "rm", "icaro-egress-"+ns+"-"+p).Run()
		}
	})
	h.icaro(context.Background(), "serve", "--background")
	d := &checksDaemon{harness: h, forge: gh.forge, sock: filepath.Join(h.home, "run", "icaro.sock")}
	d.credential("github", "webhook_secret", forgeHookToken)
	d.credential("github", "app_id", strconv.Itoa(forgeAppID))
	key := filepath.Join(h.home, "app.pem")
	if err := os.WriteFile(key, gh.keyPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	h.icaro(context.Background(), "credential", "add", "github", "app_private_key", "--file", key, "--yes")
	d.apply("factory-plan", factoryWorkflow(t, "factory-plan", gh.URL))
	d.apply("factory-implement", factoryWorkflow(t, "factory-implement", gh.URL))

	// Planning: icaro:triage becomes icaro:plan-review, with the plan on
	// the issue. The agent saw the issue's text.
	d.hook("github", "issues", gh.label("icaro:triage"))
	plan := settle(d, d.runOf("factory-plan", 1))
	labels, comments, _ := gh.state(factoryIssue)
	if !slices.Equal(labels, []string{"icaro:plan-review"}) {
		t.Fatalf("labels after planning: %v (run %+v)", labels, plan)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "## Plan") || !strings.Contains(comments[0], "Add dark.css and a toggle (issue seen).") {
		t.Fatalf("the plan comment: %q", comments)
	}

	// Implementing: the agent's branch is pushed through the relay, its
	// push to main is refused, and a pull request from the branch closes
	// the issue.
	d.hook("github", "issues", gh.label("icaro:ready"))
	impl := settle(d, d.runOf("factory-implement", 1))
	branch := "icaro/issue-" + strconv.Itoa(factoryIssue)
	if got := gh.rev(factoryRepo, "refs/heads/main"); got != mainSHA {
		t.Fatalf("main moved: %s, was %s", got, mainSHA)
	}
	head := gh.rev(factoryRepo, "refs/heads/"+branch)
	if head == "" || head == mainSHA {
		t.Fatalf("the branch was not pushed: %q (run %+v)", head, impl)
	}
	if got := gh.show(factoryRepo, branch, "dark.css"); !strings.Contains(got, "background") {
		t.Fatalf("dark.css on the branch: %q", got)
	}
	labels, _, pulls := gh.state(factoryIssue)
	if !slices.Equal(labels, []string{"icaro:review"}) {
		t.Fatalf("labels after implementing: %v", labels)
	}
	if len(pulls) != 1 {
		t.Fatalf("pull requests: %+v", pulls)
	}
	pr := pulls[0]
	if pr.Head != branch || pr.Base != "main" || pr.HeadSHA != head || pr.Title != "Add dark mode" {
		t.Fatalf("the pull request: %+v", pr)
	}
	if !strings.Contains(pr.Body, "Closes #7") || !strings.Contains(pr.Body, "Adds dark.css (issue seen). Push to main: refused.") {
		t.Fatalf("the pull request's body: %q", pr.Body)
	}
	gh.mu.Lock()
	refused := gh.refused
	gh.mu.Unlock()
	if refused != 0 {
		t.Fatalf("%d requests reached GitHub without a minted token", refused)
	}
}

// settle waits for a run to end and fails the test, with the run and its
// logs, unless it succeeded.
func settle(d *checksDaemon, id string) runJSON {
	d.t.Helper()
	var r runJSON
	waitFor(d.t, "run "+id+" to end", func() bool {
		r = d.run(id)
		return r.FinishedAt != nil
	})
	if r.Status != "succeeded" {
		out, _ := d.icaroErr(context.Background(), "", "runs", "logs", id)
		d.t.Fatalf("run %s of %s %s: %+v\n%s", id, r.Workflow, r.Status, r.Steps, out)
	}
	return r
}
