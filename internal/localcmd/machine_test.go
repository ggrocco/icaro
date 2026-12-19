package localcmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"icaro/internal/apiclient"
)

// withMachine swaps the host's edges for the test: edit receives a copy of
// the real machine to change, and host is restored at cleanup.
func withMachine(t *testing.T, edit func(m *machine)) {
	t.Helper()
	old := host
	m := host
	edit(&m)
	host = m
	t.Cleanup(func() { host = old })
}

// ranCmd is one program the commands started through host.run.
type ranCmd struct {
	name string
	args []string
	env  []string
}

// recordRuns makes host.run record every program instead of starting it,
// and return err.
func recordRuns(t *testing.T, err error) *[]ranCmd {
	t.Helper()
	var ran []ranCmd
	withMachine(t, func(m *machine) {
		m.run = func(_ context.Context, name string, args, env []string) error {
			ran = append(ran, ranCmd{name, args, env})
			return err
		}
	})
	return &ran
}

// fakeDaemon serves routes ("METHOD /path" -> JSON reply, or an int status
// for an error) as a remote daemon and points the client settings at it.
// It returns the requests it saw, in order.
func fakeDaemon(t *testing.T, routes map[string]any) func() []string {
	t.Helper()
	daemonEnv(t)
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		seen = append(seen, key+queryOf(r))
		mu.Unlock()
		reply, ok := routes[key]
		if !ok {
			http.Error(w, `{"error":"no route `+key+`"}`, http.StatusNotFound)
			return
		}
		if code, ok := reply.(int); ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"refused by the fake daemon"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ICARO_DAEMON__URL", srv.URL)
	t.Setenv("ICARO_DAEMON__TOKEN", "test-token")
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func queryOf(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return ""
	}
	return "?" + r.URL.RawQuery
}

var (
	runningSession = apiclient.Session{ID: "s1", Status: apiclient.SessionRunning}
	sessionExec    = apiclient.SessionExec{
		SessionID: "s1", ContainerID: "ctr1", User: "1000:1000", Workdir: "/work",
		Agent: "claude", AgentCmd: []string{"claude", "--resume"},
	}
)

func TestShRunsDockerExecInTheRepositorySession(t *testing.T) {
	fakeDaemon(t, map[string]any{
		"POST /api/v1/sessions/ensure":  runningSession,
		"GET /api/v1/sessions/s1/exec":  sessionExec,
		"GET /api/v1/sessions/s2/exec":  apiclient.SessionExec{SessionID: "s2", ContainerID: "ctr2"},
		"GET /api/v1/sessions/bad/exec": http.StatusNotFound,
	})
	t.Setenv("ICARO_DOCKER__HOST", "tcp://engine:2376")
	ran := recordRuns(t, nil)

	mustCLI(t, "sh")
	mustCLI(t, "sh", "s2", "--", "echo", "hi")
	if len(*ran) != 2 {
		t.Fatalf("ran %v", *ran)
	}
	first, second := (*ran)[0], (*ran)[1]
	if first.name != "docker" || first.args[0] != "exec" || !contains(first.args, "ctr1") ||
		strings.Join(first.env, ",") != "DOCKER_HOST=tcp://engine:2376" {
		t.Errorf("sh: %+v", first)
	}
	if contains(first.args, "-t") {
		t.Errorf("sh without a terminal asked for a TTY: %v", first.args)
	}
	if !contains(second.args, "ctr2") || strings.Join(second.args[len(second.args)-2:], " ") != "echo hi" {
		t.Errorf("sh s2 -- echo hi: %v", second.args)
	}
	failCLI(t, "refused by the fake daemon", "sh", "bad")
}

func TestShUsesATTYOnATerminal(t *testing.T) {
	fakeDaemon(t, map[string]any{"GET /api/v1/sessions/s1/exec": sessionExec})
	t.Setenv("ICARO_DOCKER__HOST", "")
	ran := recordRuns(t, nil)
	withMachine(t, func(m *machine) { m.isTerminal = func(*os.File) bool { return true } })
	mustCLI(t, "sh", "s1")
	if r := (*ran)[0]; !contains(r.args, "-t") || len(r.env) != 0 {
		t.Errorf("sh on a terminal: %+v", r)
	}
}

func TestShRefusesASessionThatIsNotRunning(t *testing.T) {
	fakeDaemon(t, map[string]any{
		"POST /api/v1/sessions/ensure": apiclient.Session{ID: "s1", Status: "failed", Error: "image pull"},
	})
	recordRuns(t, nil)
	failCLI(t, "session s1 is failed image pull", "sh")
}

func TestShReportsDaemonErrors(t *testing.T) {
	fakeDaemon(t, map[string]any{"POST /api/v1/sessions/ensure": http.StatusConflict})
	recordRuns(t, nil)
	failCLI(t, "refused by the fake daemon", "sh")
	failCLI(t, "refused by the fake daemon", "claude")
}

func TestAgentCommandRunsTheProfilesAgent(t *testing.T) {
	seen := fakeDaemon(t, map[string]any{
		"POST /api/v1/sessions/ensure": runningSession,
		"GET /api/v1/sessions/s1/exec": sessionExec,
	})
	ran := recordRuns(t, errors.New("docker: not found"))
	failCLI(t, "docker: not found", "claude", "--model", "x")
	args := (*ran)[0].args
	if strings.Join(args[len(args)-4:], " ") != "claude --resume --model x" {
		t.Errorf("claude: %v", args)
	}
	// The terminal lease is taken in the background and may or may not
	// have reached the daemon before docker failed; it is left out.
	var got []string
	for _, r := range seen() {
		if r != "POST /api/v1/sessions/s1/terminal" {
			got = append(got, r)
		}
	}
	if strings.Join(got, ", ") != "POST /api/v1/sessions/ensure, GET /api/v1/sessions/s1/exec" {
		t.Errorf("requests: %v", seen())
	}
}

func TestAgentCommandNeedsAnAgent(t *testing.T) {
	fakeDaemon(t, map[string]any{
		"POST /api/v1/sessions/ensure": runningSession,
		"GET /api/v1/sessions/s1/exec": apiclient.SessionExec{SessionID: "s1", ContainerID: "ctr1"},
	})
	t.Setenv("ICARO_PROFILE", "shell")
	ran := recordRuns(t, nil)
	failCLI(t, "profile shell has no agent", "codex")
	if len(*ran) != 0 {
		t.Errorf("ran %v", *ran)
	}
}

func TestSessionAttach(t *testing.T) {
	fakeDaemon(t, map[string]any{
		"GET /api/v1/sessions/s1/exec":  sessionExec,
		"GET /api/v1/sessions/bad/exec": http.StatusNotFound,
	})
	ran := recordRuns(t, nil)
	mustCLI(t, "session", "attach", "s1")
	mustCLI(t, "session", "attach", "s1", "--", "bash")
	if a := (*ran)[0].args; strings.Join(a[len(a)-2:], " ") != "claude --resume" {
		t.Errorf("attach runs the agent: %v", a)
	}
	if a := (*ran)[1].args; a[len(a)-1] != "bash" {
		t.Errorf("attach -- bash: %v", a)
	}
	failCLI(t, "refused by the fake daemon", "session", "attach", "bad")
}

func TestLoginRunsTheSeedContainerAndEndsTheLease(t *testing.T) {
	seen := fakeDaemon(t, map[string]any{
		"POST /api/v1/profiles/claude/login": apiclient.LoginInfo{
			Profile: "claude", Image: "img@sha256:abc", SeedDir: "/seed", User: "1000:1000",
			Command: []string{"claude", "login"},
			Egress:  apiclient.Attachment{Network: "icaro-egress-claude", Env: []string{"HTTPS_PROXY=http://p:3128"}},
		},
		"DELETE /api/v1/profiles/claude/login": map[string]any{},
		"POST /api/v1/profiles/busy/login":     http.StatusConflict,
	})
	// The local daemon made the run dir the seccomp profile is written to.
	if err := os.MkdirAll(filepath.Join(os.Getenv("ICARO_HOME"), "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	ran := recordRuns(t, nil)
	withMachine(t, func(m *machine) { m.isTerminal = func(*os.File) bool { return true } })
	out := mustCLI(t, "login", "claude", "--force")
	if !strings.Contains(out, "logging in claude") {
		t.Errorf("output: %s", out)
	}
	args := (*ran)[0].args
	for _, want := range []string{"run", "-t", "icaro-egress-claude", "HTTPS_PROXY=http://p:3128", "img@sha256:abc"} {
		if !contains(args, want) {
			t.Errorf("login args lack %q: %v", want, args)
		}
	}
	got := seen()
	if len(got) != 2 || got[0] != "POST /api/v1/profiles/claude/login?force=true" || got[1] != "DELETE /api/v1/profiles/claude/login" {
		t.Errorf("requests: %v", got)
	}
	failCLI(t, "refused by the fake daemon", "login", "busy")
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
