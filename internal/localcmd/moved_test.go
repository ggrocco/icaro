package localcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"icaro/internal/apiclient"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeAPI serves canned responses, for client paths the real daemon only
// reaches with Docker (a running session, a run streaming logs).
func fakeAPI(t *testing.T, routes map[string]string) *apiclient.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		if strings.HasPrefix(body, "event:") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	daemonEnv(t)
	t.Setenv("ICARO_DAEMON__URL", srv.URL)
	t.Setenv("ICARO_DAEMON__TOKEN", "tok")
	return apiclient.New(srv.URL, "tok")
}

func TestAgentCommandsNeedARunningSession(t *testing.T) {
	fakeAPI(t, map[string]string{
		"POST /api/v1/sessions/ensure": `{"id":"s1","status":"error","error":"docker down"}`,
	})
	t.Chdir(t.TempDir())
	failCLI(t, "session s1 is error docker down", "claude", "--help")
	failCLI(t, "session s1 is error docker down", "sh")
	t.Setenv("ICARO_PROFILE", "plain")
	failCLI(t, "session s1 is error", "codex")
}

func TestAgentCommandRefusesProfileWithoutAgent(t *testing.T) {
	fakeAPI(t, map[string]string{
		"POST /api/v1/sessions/ensure": `{"id":"s1","status":"running"}`,
		"GET /api/v1/sessions/s1/exec": `{"session_id":"s1","container_id":"c1","user":"1000:1000","workdir":"/workspace"}`,
	})
	t.Chdir(t.TempDir())
	failCLI(t, "profile claude has no agent; use `icaro sh`", "claude")
}

// Exec commands need a session the daemon reports; there is none here.
func TestExecCommandsNeedASession(t *testing.T) {
	startDaemon(t)
	failCLI(t, "", "session", "attach", "ses_nope")
	failCLI(t, "", "sh", "ses_nope", "--", "true")

	// The implicit create of `sh` fails fast instead of waiting for
	// Docker, and leaves no session behind.
	repo := filepath.Join(t.TempDir(), "app")
	gitIn(t, "", "init", "--quiet", repo)
	gitIn(t, repo, "commit", "--quiet", "--allow-empty", "-m", "init")
	t.Chdir(repo)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	out, err := runCLICtx(ctx, "sh", "--", "true")
	if err == nil || !strings.Contains(err.Error(), "docker is not reachable") || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("icaro sh: %v\n%s", err, out)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("icaro sh took %v", d)
	}
	wantCLI(t, []string{"session", "list", "--json"}, "[]")
}

func TestSchemaCommand(t *testing.T) {
	daemonEnv(t)
	wantCLI(t, []string{"schema"}, `"$schema"`)
}

func TestDoctorReportsAndPurgesExpiredMemories(t *testing.T) {
	startDaemon(t)
	repo := projectRepo(t)
	mustCLI(t, "memory", "--project", repo, "write", "--kind", "task", "--title", "short-lived", "--ttl", "1s")
	time.Sleep(1100 * time.Millisecond)

	// Docker is unreachable, so doctor reports errors overall; the memory
	// check still runs and warns about the expired memory.
	out, err := runCLI(t, "", "doctor")
	if err == nil || !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "1 expired memories not yet purged") {
		t.Fatalf("doctor output:\n%s", out)
	}
	out, _ = runCLI(t, "", "doctor", "--fix", "--json")
	if !strings.Contains(out, "purged 1") {
		t.Fatalf("doctor --fix:\n%s", out)
	}
	out, _ = runCLI(t, "", "doctor")
	if !strings.Contains(out, "no expired memories pending purge") {
		t.Fatalf("doctor after fix:\n%s", out)
	}
}

const safeCompose = `services:
  web:
    image: mirror.gcr.io/library/nginx:1.27
    ports: ["8080:80"]
`

const privilegedCompose = `services:
  web:
    image: mirror.gcr.io/library/nginx:1.27
    privileged: true
`

// `icaro preview lint` runs offline against the local store; an allowed
// finding shows as such.
func TestPreviewLint(t *testing.T) {
	startDaemon(t)
	safe := t.TempDir()
	writeFile(t, safe, "compose.yaml", safeCompose)
	risky := t.TempDir()
	writeFile(t, risky, "compose.yaml", privilegedCompose)

	wantCLI(t, []string{"preview", "lint", safe}, "ok: ", "passes the preview policy")
	wantCLI(t, []string{"preview", "lint", "--json", safe}, `"compose_file"`)
	out, err := runCLI(t, "", "preview", "lint", risky)
	if err == nil || !strings.Contains(err.Error(), "blocked finding(s)") || !strings.Contains(out, "[BLOCKED]") {
		t.Fatalf("lint risky: %v\n%s", err, out)
	}
	out, _ = runCLI(t, "", "preview", "lint", "--json", risky)
	var res struct {
		Blocked []struct {
			ID string `json:"id"`
		} `json:"blocked"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Blocked) == 0 {
		t.Fatalf("lint --json: %v\n%s", err, out)
	}
	failCLI(t, "", "preview", "lint", t.TempDir()) // no compose file
	wantCLI(t, []string{"preview", "allow", risky, "--finding", res.Blocked[0].ID, "--yes"}, "[allowed]")
	wantCLI(t, []string{"preview", "lint", risky}, "[allowed]")
}
