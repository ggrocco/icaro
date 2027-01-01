//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/container"
)

// The fake forge's credentials, as a test configures them. They open
// nothing but the forge.
const (
	forgeAppID     = 4242
	forgeInstall   = 77
	forgePAT       = "ghp_e2eE2eE2eE2eE2eE2eE2eE2eE2eE2eE2eE2e" //nolint:gosec // the fake forge's token
	forgeLabToken  = "glpat-e2eE2eE2eE2eE2eE2e"                 //nolint:gosec // the fake forge's token
	forgeHookToken = "e2e-webhook-secret"                       //nolint:gosec // the fake forge's webhook secret
)

// forge emulates the GitHub and GitLab REST endpoints the commit-check
// reporters call (ADR 0061), with their authentication: a GitHub App's
// RS256 JWT and the installation tokens it mints, a personal token for
// commit statuses, and a GitLab PRIVATE-TOKEN. GitLab's API lives under
// /api/v4. It keeps what a provider keeps (each check run, each status
// transition) and every request, and it can be told to answer 500 to
// every report.
type forge struct {
	t   *testing.T
	URL string
	key *rsa.PrivateKey

	mu       sync.Mutex
	fail     bool
	hold     chan struct{} // while set, a created check run's answer waits for it to close
	nextID   int64
	tokens   map[string]bool
	runs     map[int64]*fakeCheckRun
	order    []int64
	statuses map[string][]string // "gh <repo> <sha> <context>" or "gl <project> <sha> <name>"
	reports  int                 // report requests answered, including refused ones
}

// fakeCheckRun is a GitHub check run as GitHub keeps it.
type fakeCheckRun struct {
	ID         int64
	Repo, SHA  string
	Name       string
	ExternalID string
	// States is every status (completed as completed/<conclusion>) the
	// check run was created or updated with, in order; repeated states
	// are kept.
	States      []string
	Title       string
	Summary     string
	Annotations []map[string]any
	// AnnotationRequests counts the requests that carried annotations.
	AnnotationRequests int
}

func newForge(t *testing.T) *forge {
	t.Helper()
	f := forgeState(t)
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// forgeState is a forge with no server yet, for a test that serves it
// with more endpoints or over TLS.
func forgeState(t *testing.T) *forge {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &forge{t: t, key: key, nextID: 1000, tokens: map[string]bool{}, runs: map[int64]*fakeCheckRun{}, statuses: map[string][]string{}}
}

// minted reports whether tok is an installation token the forge minted.
func (f *forge) minted(tok string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[tok]
}

// keyPEM is the App's private key as GitHub downloads it.
func (f *forge) keyPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(f.key)})
}

// failReports makes every report request answer 500 (or stop doing so).
func (f *forge) failReports(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = on
}

// holdCreates makes the forge keep each new check run but hold back its
// answer until release is called, or the caller hangs up: a daemon that
// dies meanwhile never learns the check run's id.
func (f *forge) holdCreates() (release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = make(chan struct{})
	h := f.hold
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.hold == h {
			f.hold = nil
		}
		close(h)
	}
}

func (f *forge) serve(w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	f.handle(rec, r)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.Method == http.MethodPost && len(parts) == 4 && parts[3] == "check-runs" && rec.Code == http.StatusCreated {
		f.mu.Lock()
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
	}
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (f *forge) handle(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		if err := json.Unmarshal(b, &body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	// GET /repos/{owner}/{repo}/installation (App JWT)
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		if !f.validJWT(r) {
			answer(http.StatusUnauthorized, map[string]string{"message": "A JSON web token could not be decoded"})
			return
		}
		answer(http.StatusOK, map[string]any{"id": forgeInstall})
	// POST /app/installations/{id}/access_tokens (App JWT)
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[3] == "access_tokens":
		if !f.validJWT(r) || parts[2] != strconv.Itoa(forgeInstall) {
			answer(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
			return
		}
		tok := fmt.Sprintf("ghs_e2e%032d", len(f.tokens)+1)
		f.tokens[tok] = true
		answer(http.StatusCreated, map[string]any{"token": tok, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	// GET /repos/{owner}/{repo}/commits/{sha}/check-runs?check_name= (installation token)
	case r.Method == http.MethodGet && len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits" && parts[5] == "check-runs":
		if !f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			answer(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
			return
		}
		repo, name := parts[1]+"/"+parts[2], r.URL.Query().Get("check_name")
		list := []map[string]any{}
		for _, id := range f.order {
			if c := f.runs[id]; c.Repo == repo && c.SHA == parts[4] && (name == "" || c.Name == name) {
				list = append(list, map[string]any{"id": c.ID, "name": c.Name, "external_id": c.ExternalID,
					"head_sha": c.SHA, "html_url": fmt.Sprintf("https://github.test/%s/runs/%d", repo, c.ID)})
			}
		}
		answer(http.StatusOK, map[string]any{"total_count": len(list), "check_runs": list})
	// POST and PATCH /repos/{owner}/{repo}/check-runs[/{id}] (installation token)
	case len(parts) >= 4 && parts[0] == "repos" && parts[3] == "check-runs":
		f.reports++
		if f.fail {
			answer(http.StatusInternalServerError, map[string]string{"message": "Server Error"})
			return
		}
		if !f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			answer(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
			return
		}
		repo := parts[1] + "/" + parts[2]
		var c *fakeCheckRun
		switch {
		case r.Method == http.MethodPost && len(parts) == 4:
			f.nextID++
			c = &fakeCheckRun{ID: f.nextID, Repo: repo, SHA: str(body["head_sha"]), Name: str(body["name"]), ExternalID: str(body["external_id"])}
			f.runs[c.ID] = c
			f.order = append(f.order, c.ID)
		case r.Method == http.MethodPatch && len(parts) == 5:
			id, _ := strconv.ParseInt(parts[4], 10, 64)
			if c = f.runs[id]; c == nil || c.Repo != repo {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
		default:
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		state := str(body["status"])
		if state == "completed" {
			state += "/" + str(body["conclusion"])
		}
		if state != "" {
			c.States = append(c.States, state)
		}
		if out, ok := body["output"].(map[string]any); ok {
			c.Title, c.Summary = str(out["title"]), str(out["summary"])
			if anns, ok := out["annotations"].([]any); ok && len(anns) > 0 {
				c.AnnotationRequests++
				for _, a := range anns {
					if m, ok := a.(map[string]any); ok {
						c.Annotations = append(c.Annotations, m)
					}
				}
			}
		}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			status = http.StatusCreated
		}
		answer(status, map[string]any{"id": c.ID, "html_url": fmt.Sprintf("https://github.test/%s/runs/%d", repo, c.ID), "status": body["status"]})
	// POST /repos/{owner}/{repo}/statuses/{sha} (personal token)
	case r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "repos" && parts[3] == "statuses":
		f.reports++
		if f.fail {
			answer(http.StatusInternalServerError, map[string]string{"message": "Server Error"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+forgePAT {
			answer(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
			return
		}
		k := "gh " + parts[1] + "/" + parts[2] + " " + parts[4] + " " + str(body["context"])
		f.statuses[k] = append(f.statuses[k], str(body["state"]))
		f.nextID++
		answer(http.StatusCreated, map[string]any{"id": f.nextID, "state": body["state"], "url": f.URL + r.URL.Path})
	// POST /api/v4/projects/{id}/statuses/{sha} (PRIVATE-TOKEN)
	case r.Method == http.MethodPost && len(parts) == 6 && parts[0] == "api" && parts[2] == "projects" && parts[4] == "statuses":
		f.reports++
		if f.fail {
			answer(http.StatusInternalServerError, map[string]string{"message": "500 Internal Server Error"})
			return
		}
		if r.Header.Get("PRIVATE-TOKEN") != forgeLabToken {
			answer(http.StatusUnauthorized, map[string]string{"message": "401 Unauthorized"})
			return
		}
		k := "gl " + parts[3] + " " + parts[5] + " " + str(body["name"])
		state := str(body["state"])
		// GitLab refuses a transition into the state a status has.
		if h := f.statuses[k]; len(h) > 0 && h[len(h)-1] == state {
			answer(http.StatusBadRequest, map[string]string{"message": "Cannot transition status via :" + state + " from :" + state})
			return
		}
		f.statuses[k] = append(f.statuses[k], state)
		f.nextID++
		answer(http.StatusCreated, map[string]any{"id": f.nextID, "status": state})
	default:
		answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

// validJWT checks an App JWT as GitHub does: RS256 under the App's key,
// issued by the App, not expired. f.mu is held.
func (f *forge) validJWT(r *http.Request) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	p := strings.Split(tok, ".")
	if len(p) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(p[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	if rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(p[1])
	if err != nil {
		return false
	}
	var claims struct {
		Iss any   `json:"iss"`
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || fmt.Sprint(claims.Iss) != strconv.Itoa(forgeAppID) {
		return false
	}
	return time.Now().Unix() < claims.Exp
}

// checkRuns returns copies of the check runs, in creation order.
func (f *forge) checkRuns() []fakeCheckRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeCheckRun, 0, len(f.order))
	for _, id := range f.order {
		c := *f.runs[id]
		c.States = append([]string(nil), c.States...)
		c.Annotations = append([]map[string]any(nil), c.Annotations...)
		out = append(out, c)
	}
	return out
}

// checkRun returns the check runs with this name.
func (f *forge) checkRunsNamed(name string) []fakeCheckRun {
	var out []fakeCheckRun
	for _, c := range f.checkRuns() {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

// statusHistory returns one commit status's transitions.
func (f *forge) statusHistory(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.statuses[key]...)
}

// reportCount is how many report requests the forge answered.
func (f *forge) reportCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reports
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// checksDaemon is a daemon whose github and gitlab integrations talk to
// a fake forge.
type checksDaemon struct {
	*harness
	forge *forge
	sock  string
}

// Credential sets a daemon can be given.
const (
	credsApp = "app" // the GitHub App, plus the GitLab token
	credsPAT = "pat" // a GitHub personal token only, plus the GitLab token
)

// newChecksDaemon starts a daemon whose integrations report to f, with
// the given credentials, and up to maxRuns concurrent runs.
func newChecksDaemon(t *testing.T, f *forge, creds string, maxRuns int) *checksDaemon {
	t.Helper()
	h := newHarness(t)
	initRepo(t, h)
	cfg := filepath.Join(h.home, "config", "icaro.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cfg, string(b)+fmt.Sprintf(`workflows:
  max_runs: %d
integrations:
  github:
    base_url: %s
    allow_private: true
  gitlab:
    base_url: %s/api/v4
    allow_private: true
`, maxRuns, f.URL, f.URL))
	t.Cleanup(func() {
		_ = command("docker", "network", "rm", "icaro-egress-"+container.Namespace(h.home)+"-workflow").Run()
	})
	h.icaro(context.Background(), "serve", "--background")
	d := &checksDaemon{harness: h, forge: f, sock: filepath.Join(h.home, "run", "icaro.sock")}
	d.credential("github", "webhook_secret", forgeHookToken)
	d.credential("gitlab", "webhook_secret", forgeHookToken)
	d.credential("gitlab", "token", forgeLabToken)
	switch creds {
	case credsApp:
		d.credential("github", "app_id", strconv.Itoa(forgeAppID))
		key := filepath.Join(h.home, "app.pem")
		if err := os.WriteFile(key, f.keyPEM(), 0o600); err != nil {
			t.Fatal(err)
		}
		h.icaro(context.Background(), "credential", "add", "github", "app_private_key", "--file", key, "--yes")
	case credsPAT:
		d.credential("github", "token", forgePAT)
	}
	return d
}

// credential stores integration.name = value.
func (d *checksDaemon) credential(integ, name, value string) {
	d.t.Helper()
	if out, err := d.icaroErr(context.Background(), value, "credential", "add", integ, name, "--yes"); err != nil {
		d.t.Fatalf("credential add %s %s: %v\n%s", integ, name, err, out)
	}
}

// apply saves a workflow from YAML.
func (d *checksDaemon) apply(name, yaml string) {
	d.t.Helper()
	p := filepath.Join(d.home, name+".yaml")
	writeFile(d.t, p, yaml)
	d.icaro(context.Background(), "workflow", "apply", p)
}

// hook posts a webhook to the daemon as the forge would, signed with the
// webhook secret, and returns the delivery id.
func (d *checksDaemon) hook(integ, event string, payload any) string {
	d.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		d.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://icaro/hooks/"+integ, bytes.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	id := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	req.Header.Set("Content-Type", "application/json")
	switch integ {
	case "github":
		mac := hmac.New(sha256.New, []byte(forgeHookToken))
		mac.Write(body)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-GitHub-Delivery", id)
	case "gitlab":
		req.Header.Set("X-Gitlab-Token", forgeHookToken)
		req.Header.Set("X-Gitlab-Event", event)
		req.Header.Set("X-Gitlab-Event-UUID", id)
	}
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dl net.Dialer
			return dl.DialContext(ctx, "unix", d.sock)
		},
	}}
	resp, err := c.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		d.t.Fatalf("hook %s %s: HTTP %d: %s", integ, event, resp.StatusCode, out)
	}
	return id
}

// runOf waits for the run a delivery started and returns its id.
func (d *checksDaemon) runOf(workflow string, n int) string {
	d.t.Helper()
	var id string
	waitFor(d.t, fmt.Sprintf("run %d of %s", n, workflow), func() bool {
		runs := d.runs(workflow)
		if len(runs) < n {
			return false
		}
		id = runs[n-1].ID
		return true
	})
	return id
}

// runs lists a workflow's runs, oldest first.
func (d *checksDaemon) runs(workflow string) []runJSON {
	d.t.Helper()
	var all []runJSON
	out := d.icaro(context.Background(), "runs", "list", "--workflow", workflow, "--json")
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		d.t.Fatalf("runs list: %v\n%s", err, out)
	}
	var mine []runJSON
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Workflow == workflow {
			mine = append(mine, all[i])
		}
	}
	return mine
}

// run reads one run.
func (d *checksDaemon) run(id string) runJSON {
	d.t.Helper()
	var r runJSON
	out := d.icaro(context.Background(), "runs", "get", id, "--json")
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		d.t.Fatalf("runs get: %v\n%s", err, out)
	}
	return r
}

// waitRun waits until a run has status.
func (d *checksDaemon) waitRun(id, status string) runJSON {
	d.t.Helper()
	var r runJSON
	waitFor(d.t, "run "+id+" "+status, func() bool {
		r = d.run(id)
		return r.Status == status
	})
	return r
}

type runJSON struct {
	ID         string          `json:"id"`
	Workflow   string          `json:"workflow"`
	Version    int             `json:"version"`
	Status     string          `json:"status"`
	Trigger    json.RawMessage `json:"trigger"`
	Actor      string          `json:"actor"`
	RerunOf    string          `json:"rerun_of"`
	StartedAt  *string         `json:"started_at"`
	FinishedAt *string         `json:"finished_at"`
	Steps      []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"steps"`
	Checks []struct {
		Name  string `json:"name"`
		Step  string `json:"step"`
		State string `json:"state"`
		Note  string `json:"note"`
		Off   string `json:"off"`
		URL   string `json:"url"`
		Error string `json:"error"`
	} `json:"checks"`
}
