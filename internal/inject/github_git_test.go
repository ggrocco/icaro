package inject

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi" //nolint:gosec // serves git http-backend to the test; Go is far past the Httpoxy fix
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGitHubRelayRealGit runs the git a step runs, with the variables
// GitHubEnv gives it, against git http-backend behind the relay: the
// clone and push work with only the placeholder in the container, the
// upstream sees only the minted token, and another repository is refused.
func TestGitHubRelayRealGit(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	run := func(dir string, env []string, args ...string) (string, error) {
		cmd := exec.Command(gitPath, args...) //nolint:gosec // test git
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "HOME="+root, "GIT_CONFIG_NOSYSTEM=1"), env...)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	for _, repo := range []string{"Acme/App.git", "acme/other.git"} {
		if out, err := run(root, nil, "init", "--bare", "--quiet", "-b", "main", filepath.Join(root, "srv", repo)); err != nil {
			t.Fatal(out, err)
		}
		if out, err := run(filepath.Join(root, "srv", repo), nil, "config", "http.receivepack", "true"); err != nil {
			t.Fatal(out, err)
		}
	}
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + filepath.Join(root, "srv"), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=icaro"}}
	seenAuth := make(chan string, 64)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth <- r.Header.Get("Authorization")
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+ghToken)) {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	steps := &fakeSteps{up: GitHubUpstream{API: upstream.URL + "/api/v3", Git: upstream.URL, Transport: upstream.Client().Transport}}
	h := &Handler{Profile: "workflow", GitHub: steps, Audit: memAudit{ch: make(chan Entry, 256)}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	relay := httptest.NewServer(h)
	t.Cleanup(relay.Close)

	// What the engine puts in the step's container (the step's web base
	// is GitHub's; here the TLS upstream's).
	env := GitHubEnv(relay.URL, "https://github.example", ghPlaceholder)
	for _, kv := range env {
		if strings.Contains(kv, ghToken) {
			t.Fatal("the real token is in the container:", kv)
		}
	}
	work := filepath.Join(root, "work")
	if out, err := run(root, env, "clone", "--quiet", "https://github.example/acme/app.git", work); err != nil {
		t.Fatal(out, err)
	}
	if err := os.WriteFile(filepath.Join(work, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "f"}, {"-c", "user.name=s", "-c", "user.email=s@x", "commit", "-q", "-m", "x"}} {
		if out, err := run(work, env, args...); err != nil {
			t.Fatal(out, err)
		}
	}
	if out, err := run(work, env, "push", "--quiet", "origin", "HEAD:main"); err != nil {
		t.Fatal(out, err)
	}
	if out, err := run(filepath.Join(root, "srv", "Acme/App.git"), nil, "log", "--oneline", "main"); err != nil || !strings.Contains(out, "x") {
		t.Fatal("the push landed:", out, err)
	}
	if out, err := run(work, env, "push", "--quiet", "https://github.example/acme/other.git", "HEAD:main"); err == nil || !strings.Contains(out, "403") {
		t.Fatal("another repository is refused:", out, err)
	}
	if out, _ := run(filepath.Join(root, "srv", "acme/other.git"), nil, "rev-parse", "--verify", "-q", "main"); out != "" {
		t.Fatal("nothing reached it:", out)
	}
	close(seenAuth)
	for a := range seenAuth {
		if strings.Contains(a, ghPlaceholder) || strings.Contains(a, base64.StdEncoding.EncodeToString([]byte("x-access-token:"+ghPlaceholder))) {
			t.Fatal("the placeholder reached GitHub")
		}
	}
}
