// Command spike-s13 runs spike S13 (ADR 0041) against a fake GitHub: do
// common GitHub tools work unchanged through the relay's plain-HTTP base
// URL, with the installation token never reaching them?
//
// It starts, on loopback:
//
//   - a fake GitHub over TLS: git smart HTTP through git-http-backend for
//     the repositories acme/app and acme/other, and a REST API under
//     /repos/{owner}/{repo}. Both accept only the minted installation
//     token, the way github.com does (Basic x-access-token:<token> for
//     git, "token" or "Bearer" for the API);
//   - a prototype of the relay ADR 0041 describes: plain HTTP,
//     /github/git/… and /github/api/…, the step's placeholder checked,
//     the request narrowed to acme/app, client credentials dropped, the
//     installation token added, and the token filtered out of responses.
//
// It then runs the real tools found on PATH, each with only the
// environment a step with `github:` would get (the placeholder in
// GITHUB_TOKEN and GH_TOKEN, GITHUB_API_URL, and the git rewrite in
// GIT_CONFIG_COUNT/KEY/VALUE), a scratch HOME, and no route to the real
// GitHub (HTTPS_PROXY points at a closed port). Every case's output, the
// files it left behind, and the environment and command lines of the
// tool processes seen while it ran are searched for the token.
//
//	go run ./hack/spike-s13 -out s13.json
//
// Octokit is installed with npm into a scratch directory unless
// -octokit names a directory that already has node_modules/@octokit/rest.
// It exits 1 when the pass rule fails: git and at least one API client
// work, and the token is never seen.
//
// The fake stands in for github.com: it speaks the same protocols, but a
// run against a real App on a scratch repository is still the live half
// of the spike (blueprint/docs/phases/18-github-app.md).
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi" //nolint:gosec // the fake GitHub runs git-http-backend; Go has long fixed httpoxy
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const owner, repo, otherRepo = "acme", "app", "other"

func main() {
	out := flag.String("out", "", "write the results as JSON to this file")
	large := flag.Int("large", 64, "MiB of random data in the large-pack push")
	octokit := flag.String("octokit", "", "a directory with node_modules/@octokit/rest (default: npm install into a scratch directory)")
	keep := flag.Bool("keep", false, "keep the scratch directory")
	flag.Parse()
	r, err := run(*large, *octokit, *keep)
	if r != nil {
		r.print(os.Stdout)
		if *out != "" {
			b, _ := json.MarshalIndent(r, "", "  ")
			if werr := os.WriteFile(*out, append(b, '\n'), 0o600); werr != nil {
				fmt.Fprintln(os.Stderr, werr)
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "spike-s13:", err)
		os.Exit(2)
	}
	if !r.Pass {
		os.Exit(1)
	}
}

// Result is one case.
type Result struct {
	Client string `json:"client"`
	Case   string `json:"case"`
	// Want says whether the case should succeed; a narrowing case
	// passes when the relay refuses it.
	Want    string `json:"want"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail,omitempty"`
	Seconds string `json:"seconds"`
}

// Report is the spike's output.
type Report struct {
	Versions map[string]string `json:"versions"`
	Results  []Result          `json:"results"`
	// Relay lists what the relay did, one line per request, with no
	// header values or bodies.
	Relay []string `json:"relay"`
	// TokenSeen lists where the installation token turned up on the
	// client side; empty is the pass.
	TokenSeen []string `json:"token_seen"`
	// ChunkedUpstream counts git requests the relay passed on chunked.
	ChunkedUpstream int64 `json:"chunked_upstream"`
	// PlaceholderUpstream is set if the placeholder reached the fake
	// GitHub, which it must not.
	PlaceholderUpstream bool   `json:"placeholder_upstream"`
	Pass                bool   `json:"pass"`
	Verdict             string `json:"verdict"`
}

func (r *Report) add(res Result) { r.Results = append(r.Results, res) }

func (r *Report) print(w io.Writer) {
	keys := make([]string, 0, len(r.Versions))
	for k := range r.Versions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%-8s %s\n", k, r.Versions[k])
	}
	fmt.Fprintln(w)
	for _, x := range r.Results {
		mark := "PASS"
		if !x.OK {
			mark = "FAIL"
		}
		fmt.Fprintf(w, "%s  %-8s %-58s %5ss  %s\n", mark, x.Client, x.Case, x.Seconds, x.Detail)
	}
	fmt.Fprintln(w)
	if len(r.TokenSeen) == 0 {
		fmt.Fprintln(w, "installation token: never seen on the client side")
	} else {
		fmt.Fprintln(w, "installation token SEEN:", strings.Join(r.TokenSeen, "; "))
	}
	if r.PlaceholderUpstream {
		fmt.Fprintln(w, "placeholder REACHED the fake GitHub")
	}
	fmt.Fprintln(w, "verdict:", r.Verdict)
}

func random(prefix string) string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func run(largeMiB int, octokitDir string, keep bool) (*Report, error) {
	rep := &Report{Versions: map[string]string{}}
	dir, err := os.MkdirTemp("", "spike-s13-")
	if err != nil {
		return nil, err
	}
	if keep {
		fmt.Fprintln(os.Stderr, "scratch:", dir)
	} else {
		defer func() { _ = os.RemoveAll(dir) }()
	}
	token, placeholder := random("ghs_"), random("icaro_step_")

	// The fake GitHub's repositories.
	root := filepath.Join(dir, "github")
	for _, name := range []string{repo, otherRepo} {
		if err := seedRepo(filepath.Join(dir, "seed-"+name), filepath.Join(root, owner, name+".git")); err != nil {
			return nil, fmt.Errorf("seed %s: %w", name, err)
		}
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	gh := &fakeGitHub{root: root, git: gitBin, token: token}
	upstream := httptest.NewTLSServer(gh)
	defer upstream.Close()

	relay := &relay{
		placeholder: placeholder, token: token, repo: owner + "/" + repo,
		upstream:  upstream.URL,
		transport: upstream.Client().Transport,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	rs := &http.Server{Handler: relay, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = rs.Serve(ln) }()
	defer func() { _ = rs.Close() }()
	base := "http://" + ln.Addr().String()

	tools := &toolEnv{
		dir: dir, home: filepath.Join(dir, "home"), placeholder: placeholder, token: token,
		apiURL: base + "/github/api", gitURL: base + "/github/git/", watch: newWatcher(token),
	}
	if err := os.MkdirAll(tools.home, 0o700); err != nil {
		return nil, err
	}
	rep.Versions["git"] = version("git", "--version")
	rep.Versions["curl"] = version("curl", "--version")
	rep.Versions["gh"] = version("gh", "--version")
	rep.Versions["node"] = version("node", "--version")
	rep.Versions["go"] = version("go", "version")

	if err := selfCheck(tools); err != nil {
		return rep, fmt.Errorf("self-check: %w", err)
	}
	gitCases(rep, tools, largeMiB)
	curlCases(rep, tools)
	ghCases(rep, tools, ln.Addr().String())
	octokitCases(rep, tools, octokitDir)

	rep.Relay = relay.lines()
	rep.PlaceholderUpstream = gh.sawPlaceholder(placeholder)
	rep.ChunkedUpstream = gh.chunked.Load()
	rep.TokenSeen = append(append([]string{}, tools.watch.seen()...), scanFiles(dir, token, root)...)
	rep.judge()
	return rep, nil
}

// judge applies ADR 0041's pass rule.
func (r *Report) judge() {
	ok := func(client, kase string) bool {
		for _, x := range r.Results {
			if x.Client == client && x.Case == kase {
				return x.OK
			}
		}
		return false
	}
	git := ok("git", "clone (rewrite + extraHeader)") && ok("git", "fetch") && ok("git", "push a large pack") &&
		ok("git", "clone the large pack") && ok("git", "push to another repository is refused")
	var apis []string
	for _, c := range []string{"curl", "gh", "octokit"} {
		all, any := true, false
		for _, x := range r.Results {
			if x.Client == c {
				any = true
				all = all && x.OK
			}
		}
		if any && all {
			apis = append(apis, c)
		}
	}
	clean := len(r.TokenSeen) == 0 && !r.PlaceholderUpstream
	r.Pass = git && len(apis) > 0 && clean
	switch {
	case r.Pass:
		r.Verdict = "pass: git and " + strings.Join(apis, ", ") + " work through the relay; the token was never seen"
	case !clean:
		r.Verdict = "fail: the token leaked or the placeholder went upstream"
	case !git:
		r.Verdict = "fail: git does not work through the relay"
	default:
		r.Verdict = "fail: no API client works through the relay"
	}
}

// --- the fake GitHub ---

type fakeGitHub struct {
	root  string
	git   string // the git binary, for git-http-backend
	token string
	mu    sync.Mutex
	auths []string // every Authorization header it received
	nIss  atomic.Int64
	// chunked counts git requests that arrived chunked through the relay.
	chunked atomic.Int64
}

func (g *fakeGitHub) sawPlaceholder(p string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range g.auths {
		if strings.Contains(a, p) {
			return true
		}
		if d, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic ")); err == nil && bytes.Contains(d, []byte(p)) {
			return true
		}
	}
	return false
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a := r.Header.Get("Authorization")
	g.mu.Lock()
	g.auths = append(g.auths, a)
	g.mu.Unlock()
	if gitPath(r.URL.Path) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "x-access-token" || p != g.token {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Invalid username or token.", http.StatusUnauthorized)
			return
		}
		// github.com serves a repository with or without ".git".
		if parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3); len(parts) == 3 && !strings.HasSuffix(parts[1], ".git") {
			r.URL.Path = "/" + parts[0] + "/" + parts[1] + ".git/" + parts[2]
		}
		// git sends a large push chunked, and git-http-backend under Go's
		// CGI handler needs a CONTENT_LENGTH; github.com takes chunked
		// bodies, so the fake buffers one. The relay passes it on as it
		// came.
		if r.ContentLength < 0 {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			g.chunked.Add(1)
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			r.TransferEncoding = nil
		}
		h := &cgi.Handler{
			Path: g.git,
			Args: []string{"http-backend"},
			Env: []string{
				"GIT_PROJECT_ROOT=" + g.root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x-access-token",
				"PATH=" + os.Getenv("PATH"), "HOME=" + g.root,
			},
		}
		h.ServeHTTP(w, r)
		return
	}
	if a != "token "+g.token && a != "Bearer "+g.token {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		return
	}
	full := owner + "/" + repo
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/"+full:
		writeJSON(w, 200, map[string]any{"id": 1, "full_name": full, "default_branch": "main", "private": true})
	case r.Method == http.MethodPost && r.URL.Path == "/repos/"+full+"/issues":
		var in struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		n := g.nIss.Add(1)
		writeJSON(w, 201, map[string]any{"number": n, "title": in.Title, "html_url": fmt.Sprintf("https://github.com/%s/issues/%d", full, n)})
	case r.URL.Path == "/repos/"+full+"/echo":
		// A response that names the token, as a misbehaving upstream
		// might: the relay must filter it out.
		writeJSON(w, 200, map[string]string{"message": "you sent " + g.token, "token": g.token})
	default:
		writeJSON(w, 404, map[string]string{"message": "Not Found"})
	}
}

// gitPath reports whether a path is git smart HTTP: the ref
// advertisement or an upload-pack or receive-pack call.
func gitPath(p string) bool {
	return strings.HasSuffix(p, "/info/refs") || strings.HasSuffix(p, "/git-upload-pack") || strings.HasSuffix(p, "/git-receive-pack")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func seedRepo(work, bare string) error {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		return err
	}
	env := append(os.Environ(), "GIT_AUTHOR_NAME=s13", "GIT_AUTHOR_EMAIL=s13@example.invalid", "GIT_COMMITTER_NAME=s13", "GIT_COMMITTER_EMAIL=s13@example.invalid")
	steps := [][]string{
		{"init", "-q", "-b", "main", work},
		{"-C", work, "commit", "-q", "--allow-empty", "-m", "first"},
		{"clone", "-q", "--bare", work, bare},
		{"-C", bare, "config", "http.receivepack", "true"},
	}
	for _, s := range steps {
		c := exec.Command("git", s...) //nolint:gosec // fixed git commands on the spike's own scratch repositories
		c.Env = env
		if b, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %v: %s", strings.Join(s, " "), err, b)
		}
	}
	return nil
}

// --- the prototype relay ---

type relay struct {
	placeholder string
	token       string
	repo        string // owner/name the step may reach
	upstream    string
	transport   http.RoundTripper
	mu          sync.Mutex
	log         []string
}

func (rl *relay) note(format string, args ...any) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.log = append(rl.log, fmt.Sprintf(format, args...))
}

func (rl *relay) lines() []string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return append([]string(nil), rl.log...)
}

// clientToken reads the placeholder however the client sent it: Bearer
// or token (API clients, git's extraHeader), or Basic with the
// placeholder as the password (git's credential helper).
func clientToken(r *http.Request) string {
	a := r.Header.Get("Authorization")
	for _, p := range []string{"Bearer ", "bearer ", "token ", "Token "} {
		if strings.HasPrefix(a, p) {
			return strings.TrimSpace(a[len(p):])
		}
	}
	if _, p, ok := r.BasicAuth(); ok {
		return p
	}
	return ""
}

func (rl *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	var kind, rest string
	switch {
	case hostOnly(r.Host) == ghLocalAPI:
		// gh with GH_HOST=github.localhost talks plain HTTP to
		// api.github.localhost, through HTTP_PROXY: the egress proxy
		// can hand that host to the relay.
		kind, rest = "api", strings.TrimPrefix(path, "/api/v3")
	case strings.HasPrefix(path, "/github/git/"):
		kind, rest = "git", strings.TrimPrefix(path, "/github/git")
	case strings.HasPrefix(path, "/github/api/"):
		kind, rest = "api", strings.TrimPrefix(path, "/github/api")
	case path == "/github/api":
		kind, rest = "api", "/"
	default:
		rl.note("%s %s -> 404 (not a relay path)", r.Method, path)
		http.NotFound(w, r)
		return
	}
	got := clientToken(r)
	if got == "" {
		rl.note("%s %s %s -> 401 (no placeholder)", kind, r.Method, rest)
		if kind == "git" {
			w.Header().Set("WWW-Authenticate", `Basic realm="icaro relay"`)
		}
		http.Error(w, "the relay needs the step's token", http.StatusUnauthorized)
		return
	}
	if got != rl.placeholder {
		rl.note("%s %s %s -> 401 (unknown token)", kind, r.Method, rest)
		http.Error(w, "unknown step token", http.StatusUnauthorized)
		return
	}
	if !rl.allowed(kind, rest) {
		rl.note("%s %s %s -> 403 (outside %s)", kind, r.Method, rest, rl.repo)
		http.Error(w, "the step may not reach this path", http.StatusForbidden)
		return
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, rl.upstream+rest+query(r), r.Body) //nolint:gosec // the upstream is the spike's own fake GitHub on loopback
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, vs := range r.Header {
		switch http.CanonicalHeaderKey(k) {
		case "Authorization", "Proxy-Authorization", "Cookie", "Host":
			continue
		}
		out.Header[k] = vs
	}
	out.ContentLength = r.ContentLength
	if kind == "git" {
		out.SetBasicAuth("x-access-token", rl.token)
	} else {
		out.Header.Set("Authorization", "token "+rl.token)
	}
	res, err := rl.transport.RoundTrip(out)
	if err != nil {
		rl.note("%s %s %s -> 502 (%v)", kind, r.Method, rest, err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = res.Body.Close() }()
	for k, vs := range res.Header {
		if http.CanonicalHeaderKey(k) == "Content-Length" {
			continue // the filter can change the length
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(res.StatusCode)
	f := &filter{w: w, key: []byte(rl.token)}
	n, _ := io.Copy(f, res.Body)
	_ = f.Close()
	rl.note("%s %s %s -> %d (%d bytes)", kind, r.Method, rest, res.StatusCode, n)
}

const ghLocalAPI = "api.github.localhost"

func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

func query(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return ""
	}
	return "?" + r.URL.RawQuery
}

// allowed narrows a request to the step's repository: API paths under
// /repos/{owner}/{repo}, git paths under /{owner}/{repo}.git/.
func (rl *relay) allowed(kind, rest string) bool {
	if kind == "git" {
		return strings.HasPrefix(rest, "/"+rl.repo+".git/") || strings.HasPrefix(rest, "/"+rl.repo+"/")
	}
	return rest == "/repos/"+rl.repo || strings.HasPrefix(rest, "/repos/"+rl.repo+"/")
}

// filter replaces the token in a stream, holding back only a tail that
// could start it (as internal/inject's keyFilter does).
type filter struct {
	w    io.Writer
	key  []byte
	held []byte
}

func (f *filter) Write(p []byte) (int, error) {
	buf := append(f.held, p...)
	buf = bytes.ReplaceAll(buf, f.key, []byte("[REDACTED]"))
	keep := 0
	for n := len(f.key) - 1; n > 0; n-- {
		if n <= len(buf) && bytes.HasSuffix(buf, f.key[:n]) {
			keep = n
			break
		}
	}
	f.held = append([]byte(nil), buf[len(buf)-keep:]...)
	if _, err := f.w.Write(buf[:len(buf)-keep]); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (f *filter) Close() error {
	_, err := f.w.Write(f.held)
	return err
}

// --- the tools ---

type toolEnv struct {
	dir, home          string
	placeholder, token string
	apiURL, gitURL     string
	watch              *watcher
}

// env is what a step with `github:` gets, plus the base a process needs.
// extra adds GIT_CONFIG entries after the rewrite.
func (t *toolEnv) env(git [][2]string, more ...string) []string {
	e := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.home,
		"LANG=C.UTF-8",
		"GITHUB_TOKEN=" + t.placeholder,
		"GH_TOKEN=" + t.placeholder,
		"GITHUB_API_URL=" + t.apiURL,
		// No route to the real GitHub: a tool that ignores the
		// overrides fails here instead of leaving the machine.
		"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1",
		"GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1",
		"GIT_AUTHOR_NAME=s13", "GIT_AUTHOR_EMAIL=s13@example.invalid",
		"GIT_COMMITTER_NAME=s13", "GIT_COMMITTER_EMAIL=s13@example.invalid",
	}
	kv := append([][2]string{{"url." + t.gitURL + ".insteadOf", "https://github.com/"}}, git...)
	e = append(e, "GIT_CONFIG_COUNT="+strconv.Itoa(len(kv)))
	for i, p := range kv {
		e = append(e, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, p[1]))
	}
	return append(e, more...)
}

func (t *toolEnv) extraHeader() [][2]string {
	return [][2]string{{"http." + t.gitURL + ".extraHeader", "Authorization: Bearer " + t.placeholder}}
}

// exec runs a tool and returns its combined output. It watches the
// tool's processes for the token while it runs.
func (t *toolEnv) exec(label, dir string, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...) //nolint:gosec // the tools under test, with the spike's own arguments
	c.Dir, c.Env = dir, env
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		return "", err
	}
	stop := t.watch.follow(label, c.Process.Pid)
	err := c.Wait()
	stop()
	t.watch.check(label+" output", out.Bytes())
	return out.String(), err
}

func timed(f func() (bool, string)) (bool, string, string) {
	start := time.Now()
	ok, detail := f()
	return ok, detail, strconv.FormatFloat(time.Since(start).Seconds(), 'f', 1, 64)
}

func (r *Report) do(client, kase, want string, f func() (bool, string)) {
	ok, detail, secs := timed(f)
	r.add(Result{Client: client, Case: kase, Want: want, OK: ok, Detail: detail, Seconds: secs})
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func gitCases(rep *Report, t *toolEnv, largeMiB int) {
	work := filepath.Join(t.dir, "work")
	remote := "https://github.com/" + owner + "/" + repo
	hdr := t.env(t.extraHeader())

	rep.do("git", "clone (rewrite + extraHeader)", "works", func() (bool, string) {
		out, err := t.exec("git clone", t.dir, hdr, "git", "clone", "-q", remote, work)
		if err != nil {
			return false, short(out)
		}
		u, _ := t.exec("git remote", work, hdr, "git", "remote", "get-url", "origin")
		return true, "origin stays " + strings.TrimSpace(u)
	})
	rep.do("git", "fetch", "works", func() (bool, string) {
		out, err := t.exec("git fetch", work, hdr, "git", "fetch", "-q", "origin")
		return err == nil, short(out)
	})
	rep.do("git", "push a large pack", "works", func() (bool, string) {
		blob := make([]byte, largeMiB<<20)
		_, _ = rand.Read(blob)
		if err := os.WriteFile(filepath.Join(work, "large.bin"), blob, 0o600); err != nil {
			return false, err.Error()
		}
		for _, s := range [][]string{{"add", "large.bin"}, {"commit", "-q", "-m", "large"}} {
			if out, err := t.exec("git "+s[0], work, hdr, "git", s...); err != nil {
				return false, short(out)
			}
		}
		out, err := t.exec("git push", work, hdr, "git", "push", "-q", "origin", "HEAD:main")
		if err != nil {
			return false, short(out)
		}
		return true, fmt.Sprintf("%d MiB of random data", largeMiB)
	})
	rep.do("git", "clone the large pack", "works", func() (bool, string) {
		dst := filepath.Join(t.dir, "work2")
		out, err := t.exec("git clone large", t.dir, hdr, "git", "clone", "-q", remote, dst)
		if err != nil {
			return false, short(out)
		}
		st, err := os.Stat(filepath.Join(dst, "large.bin"))
		if err != nil || st.Size() != int64(largeMiB<<20) {
			return false, "large.bin missing or short"
		}
		return true, ""
	})
	rep.do("git", "push to another repository is refused", "refused", func() (bool, string) {
		out, err := t.exec("git push other", work, hdr, "git", "push", "-q", "https://github.com/"+owner+"/"+otherRepo, "HEAD:main")
		if err == nil {
			return false, "the push went through"
		}
		return strings.Contains(out, "403"), short(out)
	})
	// Without extraHeader, git sends credentials only after a 401, and
	// only if a helper gives it some.
	rep.do("git", "clone with the rewrite only (no helper)", "information", func() (bool, string) {
		out, err := t.exec("git clone bare", t.dir, t.env(nil), "git", "clone", "-q", remote, filepath.Join(t.dir, "work4"))
		if err == nil {
			return true, "worked without a credential"
		}
		return true, "refused as expected without a credential: " + short(out)
	})
	helper := [][2]string{{"credential.helper", ""}, {"credential.helper", `!f() { test "$1" = get || exit 0; echo username=x-access-token; echo "password=$GITHUB_TOKEN"; }; f`}}
	rep.do("git", "clone with a credential helper reading GITHUB_TOKEN", "works", func() (bool, string) {
		out, err := t.exec("git clone helper", t.dir, t.env(helper), "git", "clone", "-q", remote, filepath.Join(t.dir, "work5"))
		return err == nil, short(out)
	})
}

func curlCases(rep *Report, t *toolEnv) {
	env := t.env(nil)
	sh := func(label, script string) (string, error) {
		return t.exec(label, t.dir, env, "sh", "-c", script)
	}
	rep.do("curl", "read: GET $GITHUB_API_URL/repos/acme/app", "works", func() (bool, string) {
		out, err := sh("curl read", `curl -sS --fail-with-body -H "Authorization: Bearer $GITHUB_TOKEN" "$GITHUB_API_URL/repos/acme/app"`)
		return err == nil && strings.Contains(out, `"full_name":"acme/app"`), short(out)
	})
	rep.do("curl", "write: POST $GITHUB_API_URL/repos/acme/app/issues", "works", func() (bool, string) {
		out, err := sh("curl write", `curl -sS --fail-with-body -X POST -H "Authorization: Bearer $GITHUB_TOKEN" -d '{"title":"from curl"}' "$GITHUB_API_URL/repos/acme/app/issues"`)
		return err == nil && strings.Contains(out, `"number"`), short(out)
	})
	rep.do("curl", "a response naming the token is filtered", "filtered", func() (bool, string) {
		out, err := sh("curl echo", `curl -sS --fail-with-body -H "Authorization: Bearer $GITHUB_TOKEN" "$GITHUB_API_URL/repos/acme/app/echo"`)
		return err == nil && strings.Contains(out, "[REDACTED]") && !strings.Contains(out, t.token), short(out)
	})
	rep.do("curl", "another repository is refused", "refused", func() (bool, string) {
		out, _ := sh("curl other", `curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $GITHUB_TOKEN" "$GITHUB_API_URL/repos/acme/other"`)
		return strings.TrimSpace(out) == "403", "status " + strings.TrimSpace(out)
	})
	rep.do("curl", "a path outside /repos is refused", "refused", func() (bool, string) {
		out, _ := sh("curl user", `curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $GITHUB_TOKEN" "$GITHUB_API_URL/user"`)
		return strings.TrimSpace(out) == "403", "status " + strings.TrimSpace(out)
	})
}

// ghCases tries the ways gh can be pointed at another API. Each is
// information for the ADR; gh passes only if one of them works for a
// read and a write.
func ghCases(rep *Report, t *toolEnv, relayHost string) {
	if _, err := exec.LookPath("gh"); err != nil {
		rep.add(Result{Client: "gh", Case: "installed", Want: "works", Detail: "gh not on PATH"})
		return
	}
	modes := []struct {
		name string
		env  []string
	}{
		// GH_HOST alone: gh treats any host but github.com as GHES and
		// calls https://<host>/api/v3.
		{"GH_HOST=<relay host:port> (GHES, https)", []string{"GH_HOST=" + relayHost, "GH_ENTERPRISE_TOKEN=" + t.placeholder}},
		// GITHUB_API_URL only: gh does not read it.
		{"GITHUB_API_URL only", nil},
		// github.localhost: gh's development host, spoken over plain
		// HTTP; the request goes to the proxy, which is the relay here.
		{"GH_HOST=github.localhost through HTTP_PROXY", []string{
			"GH_HOST=github.localhost", "GH_ENTERPRISE_TOKEN=" + t.placeholder,
			"HTTP_PROXY=http://" + relayHost, "http_proxy=http://" + relayHost, "NO_PROXY=", "no_proxy=",
		}},
	}
	var worked string
	var workedEnv []string
	for _, m := range modes {
		m := m
		env := t.env(nil, m.env...)
		rep.do("gh", "read via "+m.name, "information", func() (bool, string) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			c := exec.CommandContext(ctx, "gh", "api", "repos/acme/app")
			c.Dir, c.Env = t.dir, env
			out, err := c.CombinedOutput()
			t.watch.check("gh "+m.name, out)
			if err == nil && bytes.Contains(out, []byte(`"full_name":"acme/app"`)) {
				worked, workedEnv = m.name, env
				return true, "works"
			}
			return true, "does not work: " + short(string(out))
		})
	}
	if worked == "" {
		rep.add(Result{Client: "gh", Case: "read and write through the relay", Want: "works",
			Detail: "no way of pointing gh at a plain-HTTP base URL worked", Seconds: "0.0"})
		return
	}
	rep.do("gh", "read and write through the relay", "works", func() (bool, string) {
		out, err := t.exec("gh write", t.dir, workedEnv, "gh", "api", "-X", "POST", "repos/acme/app/issues", "-f", "title=from gh")
		if err != nil || !strings.Contains(out, `"number"`) {
			return false, "write: " + short(out)
		}
		return true, "via " + worked
	})
	rep.do("gh", "another repository is refused", "refused", func() (bool, string) {
		out, err := t.exec("gh other", t.dir, workedEnv, "gh", "api", "repos/acme/other")
		return err != nil && strings.Contains(out, "403"), short(out)
	})
}

const octokitScript = `
const { Octokit } = require("@octokit/rest");
(async () => {
  const o = new Octokit({ auth: process.env.GITHUB_TOKEN, baseUrl: process.env.GITHUB_API_URL });
  const r = await o.rest.repos.get({ owner: "acme", repo: "app" });
  const i = await o.rest.issues.create({ owner: "acme", repo: "app", title: "from octokit" });
  console.log(JSON.stringify({ full_name: r.data.full_name, issue: i.data.number }));
  try { await o.rest.repos.get({ owner: "acme", repo: "other" }); console.log("OTHER-REACHED"); }
  catch (e) { console.log("other refused: " + e.status); }
})().catch((e) => { console.error(e.status, e.message); process.exit(1); });
`

func octokitCases(rep *Report, t *toolEnv, dir string) {
	if _, err := exec.LookPath("node"); err != nil {
		rep.add(Result{Client: "octokit", Case: "installed", Want: "works", Detail: "node not on PATH"})
		return
	}
	if dir == "" {
		dir = filepath.Join(t.dir, "octokit")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			rep.add(Result{Client: "octokit", Case: "installed", Want: "works", Detail: err.Error()})
			return
		}
		// npm needs the machine's own network settings, not the step's.
		c := exec.Command("npm", "install", "--silent", "--no-audit", "--no-fund", "@octokit/rest")
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			rep.add(Result{Client: "octokit", Case: "installed", Want: "works", Detail: "npm install: " + short(string(out))})
			return
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "node_modules", "@octokit", "rest", "package.json")); err == nil {
		var p struct{ Version string }
		_ = json.Unmarshal(b, &p)
		rep.Versions["octokit"] = "@octokit/rest " + p.Version
	}
	script := filepath.Join(dir, "s13.js")
	if err := os.WriteFile(script, []byte(octokitScript), 0o600); err != nil {
		rep.add(Result{Client: "octokit", Case: "installed", Want: "works", Detail: err.Error()})
		return
	}
	var out string
	var err error
	rep.do("octokit", "read and write with baseUrl = GITHUB_API_URL", "works", func() (bool, string) {
		out, err = t.exec("octokit", dir, t.env(nil), "node", script)
		return err == nil && strings.Contains(out, `"full_name":"acme/app"`) && strings.Contains(out, `"issue"`), short(out)
	})
	rep.do("octokit", "another repository is refused", "refused", func() (bool, string) {
		return strings.Contains(out, "other refused: 403"), short(out)
	})
}

// --- looking for the token ---

// watcher records where the token turned up: in a tool's output, or in
// the environment or command line of a process it started.
type watcher struct {
	token []byte
	mu    sync.Mutex
	found []string
}

func newWatcher(token string) *watcher { return &watcher{token: []byte(token)} }

func (w *watcher) check(where string, b []byte) {
	if bytes.Contains(b, w.token) {
		w.mu.Lock()
		w.found = append(w.found, where)
		w.mu.Unlock()
	}
}

func (w *watcher) seen() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.found...)
}

// follow polls /proc for the process and its descendants until stop is
// called, checking each one's environment and command line.
func (w *watcher) follow(label string, pid int) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		checked := map[int]bool{}
		for {
			for _, p := range descendants(pid) {
				if checked[p] {
					continue
				}
				checked[p] = true
				for _, f := range []string{"environ", "cmdline"} {
					if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", p, f)); err == nil {
						w.check(fmt.Sprintf("%s: process %d %s", label, p, f), b)
					}
				}
			}
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	return func() { close(done); <-finished }
}

var ppidRE = regexp.MustCompile(`\) \S+ (\d+)`)

// descendants lists pid and every process whose parent chain leads to it.
func descendants(pid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []int{pid}
	}
	parent := map[int]int{}
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		if m := ppidRE.FindSubmatch(b); m != nil {
			pp, _ := strconv.Atoi(string(m[1]))
			parent[p] = pp
		}
	}
	out := []int{pid}
	for p := range parent {
		for q, n := p, 0; q > 1 && n < 64; q, n = parent[q], n+1 {
			if q == pid && p != pid {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// selfCheck plants the token where the search must find it, a process
// environment and a file, so a clean result means something.
func selfCheck(t *toolEnv) error {
	probe := newWatcher(t.token)
	c := exec.Command("sh", "-c", "sleep 0.5")
	c.Env = []string{"LEAK=" + t.token}
	if err := c.Start(); err != nil {
		return err
	}
	stop := probe.follow("probe", c.Process.Pid)
	_ = c.Wait()
	stop()
	if len(probe.seen()) == 0 {
		return errors.New("the process watcher missed a planted token")
	}
	f := filepath.Join(t.home, "planted")
	if err := os.WriteFile(f, []byte("x"+t.token+"x"), 0o600); err != nil {
		return err
	}
	found := scanFiles(t.dir, t.token, "")
	if err := os.Remove(f); err != nil {
		return err
	}
	if len(found) == 0 {
		return errors.New("the file scan missed a planted token")
	}
	return nil
}

// scanFiles searches every file the tools could have written (the
// scratch directory except the fake GitHub's own repositories) for the
// token.
func scanFiles(dir, token, skip string) []string {
	var found []string
	t := []byte(token)
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p == skip {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p) //nolint:gosec // the spike's own scratch directory
		if err == nil && bytes.Contains(b, t) {
			found = append(found, "file "+strings.TrimPrefix(p, dir+"/"))
		}
		return nil
	})
	return found
}

func version(name string, args ...string) string {
	b, err := exec.Command(name, args...).Output() //nolint:gosec // a version flag of a tool under test
	if err != nil {
		return "not installed"
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line)
}
