package localcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/app"
	"icaro/internal/cli"
	"icaro/internal/daemon"
	"icaro/internal/mcp"
	"icaro/internal/serial"
)

func TestTokenInitMigrateAndConfig(t *testing.T) {
	daemonEnv(t)

	wantCLI(t, []string{"init"}, "master key: ", "initialized ", "next: icaro setup")
	mustCLI(t, "migrate")

	tok := strings.TrimSpace(mustCLI(t, "token", "create", "--name", "ci", "--scope", "read"))
	if tok == "" {
		t.Fatal("no token printed")
	}
	failCLI(t, `token "ci" already exists`, "token", "create", "--name", "ci")
	failCLI(t, "scope must be read, write or admin", "token", "create", "--name", "x", "--scope", "root")
	failCLI(t, `required flag(s) "name"`, "token", "create")
	wantCLI(t, []string{"token", "list"}, "NAME", "ci", "read", "-")
	// Revoking asks first; declining keeps the token.
	if out, err := runCLI(t, "n\n", "token", "revoke", "ci"); err != nil || !strings.Contains(out, "Revoke token ci?") {
		t.Fatalf("declined revoke: %v\n%s", err, out)
	}
	if out := mustCLI(t, "token", "list"); !strings.HasSuffix(strings.TrimSpace(strings.Split(out, "\n")[1]), " -") {
		t.Fatalf("a declined revoke revoked:\n%s", out)
	}
	mustCLI(t, "token", "revoke", "ci", "--yes")
	out := mustCLI(t, "token", "list")
	if strings.Count(strings.Split(out, "\n")[1], "-") == 0 || strings.HasSuffix(strings.TrimSpace(strings.Split(out, "\n")[1]), " -") {
		t.Errorf("revoked token shows no revocation time:\n%s", out)
	}
	failCLI(t, `no active token named "ci"`, "token", "revoke", "ci", "--yes")

	// config show redacts the API token.
	t.Setenv("ICARO_DAEMON__TOKEN", "super-secret")
	out = wantCLI(t, []string{"config", "show"}, "version: 1", "token: '***'")
	if strings.Contains(out, "super-secret") {
		t.Fatalf("token leaked:\n%s", out)
	}

	// An invalid daemon setting fails every local command, which loads
	// the daemon's settings; API-client commands load only the client's
	// (TestClientCommandsIgnoreDaemonSettings).
	t.Setenv("ICARO_DAEMON__UI_LISTEN", "0.0.0.0:8787")
	failCLI(t, "must be a loopback address", "config", "show")
	failCLI(t, "must be a loopback address", "migrate")
	failCLI(t, "must be a loopback address", "token", "list")
	failCLI(t, "must be a loopback address", "token", "revoke", "x")
	failCLI(t, "must be a loopback address", "token", "create", "--name", "y")
	failCLI(t, "must be a loopback address", "init")
	failCLI(t, "must be a loopback address", "usage")
	failCLI(t, "must be a loopback address", "update", "--check")
	failCLI(t, "must be a loopback address", "service", "status")
	failCLI(t, "must be a loopback address", "preview", "lint", t.TempDir())
	failCLI(t, "must be a loopback address", "doctor")
	failCLI(t, "must be a loopback address", "integration", "add", "file:///nowhere")
	failCLI(t, "must be a loopback address", "integration", "update", "x")
	failCLI(t, "must be a loopback address", "integration", "push", "x")
	failCLI(t, "must be a loopback address", "integration", "remove", "x", "--yes")
	failCLI(t, "must be a loopback address", "serve")
}

// A client loads only the client settings (ADR 0047): a daemon setting
// that the running daemon would refuse at its next start does not stop
// workflow list or config show's client half.
func TestClientCommandsIgnoreDaemonSettings(t *testing.T) {
	startDaemon(t)
	t.Setenv("ICARO_DAEMON__UI_LISTEN", "0.0.0.0:8787")
	t.Setenv("ICARO_WORKFLOWS__CONCURRENCY", "many")
	wantCLI(t, []string{"workflow", "list"}, "NAME")
	failCLI(t, "many", "config", "show")
}

// config show prints the client's daemon.url with the daemon's block.
func TestConfigShowIncludesTheClientKeys(t *testing.T) {
	daemonEnv(t)
	t.Setenv("ICARO_DAEMON__URL", "http://127.0.0.1:9")
	t.Setenv("ICARO_DAEMON__TOKEN", "s3cret")
	out := wantCLI(t, []string{"config", "show"}, "url: http://127.0.0.1:9", "token: '***'", "ui_listen: 127.0.0.1:0")
	if strings.Contains(out, "s3cret") {
		t.Fatalf("token leaked:\n%s", out)
	}
	// A client setting the client refuses fails config show too.
	t.Setenv("ICARO_DAEMON__TOKEN", "")
	failCLI(t, "daemon.url is set but no token", "config", "show")
}

func TestRemoteDaemonNeedsToken(t *testing.T) {
	daemonEnv(t)
	t.Setenv("ICARO_DAEMON__URL", "http://127.0.0.1:1")
	failCLI(t, "daemon.url is set but no token", "workflow", "list")
	failCLI(t, "daemon.url is set but no token", "mcp")
}

func TestMCPBridge(t *testing.T) {
	home := startDaemon(t)
	repo := projectRepo(t)
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}` + "\n"

	// Host mode: scoped to --project, through the daemon socket.
	restore := withStdio(t, initialize)
	_, err := runCLI(t, "", "mcp", "--project", repo, "--agent", "claude")
	out := restore()
	if err != nil || !strings.Contains(out, `"id":1`) || !strings.Contains(out, `"result"`) {
		t.Fatalf("host bridge: %v\n%s", err, out)
	}

	// Host mode from inside a repository picks it up without --project.
	t.Chdir(repo)
	restore = withStdio(t, initialize)
	_, err = runCLI(t, "", "mcp")
	if out := restore(); err != nil || !strings.Contains(out, `"result"`) {
		t.Fatalf("bridge from a repo: %v\n%s", err, out)
	}

	// Socket mode, as inside a session container; the daemon socket
	// serves /mcp too.
	restore = withStdio(t, initialize)
	_, err = runCLI(t, "", "mcp", "--socket", filepath.Join(home, "run", "icaro.sock"))
	if out := restore(); err != nil || !strings.Contains(out, `"result"`) {
		t.Fatalf("socket bridge: %v\n%s", err, out)
	}
	failCLI(t, "mcp socket", "mcp", "--socket", filepath.Join(home, "missing.sock"))

	if !isRepo(repo) || isRepo(t.TempDir()) {
		t.Error("isRepo misclassifies directories")
	}
	if orDot("") != "." || orDot("x") != "x" {
		t.Error("orDot")
	}
}

func TestMCPBridgeOverTCPNeedsToken(t *testing.T) {
	daemonEnv(t)
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer srv.Close()
	t.Setenv("ICARO_DAEMON__URL", srv.URL)
	t.Setenv("ICARO_DAEMON__TOKEN", "tok")
	restore := withStdio(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	_, err := runCLI(t, "", "mcp", "--project", t.TempDir())
	out := restore()
	if err != nil || !strings.Contains(out, `"result"`) || auth != "Bearer tok" {
		t.Fatalf("tcp bridge: %v auth=%q\n%s", err, auth, out)
	}
}

func TestUsageCommand(t *testing.T) {
	home := daemonEnv(t)
	dir := filepath.Join(home, "home", "claude", ".claude", "projects", "-workspace")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	line := func(id, model string) string {
		b, _ := json.Marshal(map[string]any{
			"type": "assistant", "timestamp": time.Now().UTC().Format(time.RFC3339), "requestId": "req_" + id,
			"message": map[string]any{"id": "msg_" + id, "model": model, "usage": map[string]any{"input_tokens": 1200, "output_tokens": 300}},
		})
		return string(b)
	}
	writeFile(t, dir, "session.jsonl", line("1", "claude-sonnet-4-20250514")+"\n"+line("2", "claude-future-9")+"\n")
	t.Setenv("ICARO_USAGE__DAILY_LIMIT_USD", "0.0001")

	wantCLI(t, []string{"usage"}, "DAY", "profile:claude", "claude-sonnet-4-20250514", "~$", "n/a", "ALERT ", "(at least; some usage is unpriced)")
	wantCLI(t, []string{"usage", "--json", "--no-save", "--since", "30d"}, `"records"`)
	failCLI(t, "", "usage", "--since", "whenever")

	// --host-claude adds the user's own transcripts; a missing directory
	// is reported as an unreadable source rather than hidden.
	t.Setenv("HOME", t.TempDir())
	wantCLI(t, []string{"usage", "--host-claude", "--no-save"}, "host")

	// Unreadable sources are rows with their error.
	printUsage(&strings.Builder{}, nil)
}

func TestUpdateCommandSafePaths(t *testing.T) {
	daemonEnv(t)
	latest := "v9.9.9"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			_, _ = w.Write([]byte(latest + "\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL)
	old := currentVersion
	currentVersion = func() string { return "v1.0.0" }
	t.Cleanup(func() { currentVersion = old })

	wantCLI(t, []string{"update", "--check"}, "update available: v1.0.0 -> v9.9.9")
	failCLI(t, "re-run with --yes", "update")
	wantCLI(t, []string{"update", "--check", "--version", "v2.0.0"}, "update available: v1.0.0 -> v2.0.0")
	// A broken release key stops the install before anything is fetched.
	t.Setenv("ICARO_UPDATE__PUBLIC_KEY", "not-a-key")
	failCLI(t, "cannot verify releases", "update", "--yes")
	latest = "v1.0.0"
	wantCLI(t, []string{"update"}, "icaro v1.0.0 is up to date (latest v1.0.0)")

	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL+"/missing")
	failCLI(t, "", "update", "--check")

	failCLI(t, "re-run with --yes", "update", "--rollback")
}

func TestServiceCommandSafePaths(t *testing.T) {
	daemonEnv(t)
	t.Setenv("HOME", t.TempDir())
	wantCLI(t, []string{"service", "install", "--dry-run"}, "# ", "serve")
	failCLI(t, "re-run with --yes", "service", "uninstall")
	// status only reads: it reports "installed: false" on a fresh home, or
	// fails when the service manager is unavailable (e.g. no systemd).
	if out, err := runCLI(t, "", "service", "status"); err == nil && !strings.Contains(out, "installed: false") {
		t.Fatalf("status on a fresh home:\n%s", out)
	}
}

// TestServeRemoteListen: a non-loopback --listen needs --allow-remote, and
// the daemon warns when it is given.
func TestServeRemoteListen(t *testing.T) {
	daemonEnv(t)
	failCLI(t, "not a loopback address", "serve", "--listen", "0.0.0.0:0")
	t.Setenv("ICARO_DAEMON__LISTEN", ":8787")
	failCLI(t, "daemon.allow_remote", "config", "show")
	t.Setenv("ICARO_DAEMON__ALLOW_REMOTE", "true")
	mustCLI(t, "config", "show")
	t.Setenv("ICARO_DAEMON__ALLOW_REMOTE", "")
	t.Setenv("ICARO_DAEMON__LISTEN", "")

	cfg, err := loadConfig(&cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Daemon.Listen, cfg.Daemon.AllowRemote = "0.0.0.0:0", true
	logs := newSyncBuffer()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, cfg, slog.New(slog.NewTextHandler(logs, nil))) }()
	waitDaemon(t, cfg, done)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "daemon.listen is not loopback") {
		t.Errorf("no warning for a remote listener:\n%s", logs.String())
	}
}

func TestServeCommand(t *testing.T) {
	daemonEnv(t)
	failCLI(t, "invalid --log-level", "serve", "--log-level", "loud")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := runCLICtx(ctx, "serve", "--listen", "127.0.0.1:0", "--pprof", "--log-level", "error")
		done <- err
	}()
	cfg := layout(t)
	waitDaemon(t, cfg, done)

	// A second daemon for the same home refuses to start, with exit code 3.
	if code := cli.Main([]string{"serve"}, Commands()...); code != 3 {
		t.Errorf("second serve exit code = %d, want 3", code)
	}
	// pprof is mounted on the socket.
	resp, err := daemon.HTTPClient(cfg.Layout(), 0).Get(daemon.SocketBaseURL + "/debug/pprof/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("pprof: %s", resp.Status)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func TestEgressProxyCommandServesUntilCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := runCLICtx(ctx, "egress-proxy", "--listen", "127.0.0.1:0", "--allow", "api.anthropic.com, ,*.example.com,private:registry.lan:5000"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLICtx(context.Background(), "egress-proxy", "--listen", "127.0.0.1:0", "--allow", "*"); err == nil || !strings.Contains(err.Error(), "must be a hostname") {
		t.Fatalf("an agent profile's proxy refuses *: %v", err)
	}
	cctx, ccancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer ccancel()
	if _, err := runCLICtx(cctx, "egress-proxy", "--computer", "--listen", "127.0.0.1:0", "--allow", "*,private:portal.lan:8443",
		"--route", "app.localhost:8780=icaro-app-1a2b3c4d-web:3000"); err != nil {
		t.Fatalf("a computer's proxy takes * and a preview route: %v", err)
	}
	// A route is a computer's alone, and is checked before listening.
	if _, err := runCLICtx(context.Background(), "egress-proxy", "--listen", "127.0.0.1:0", "--route", "app.localhost:8780=svc:3000"); err == nil || !strings.Contains(err.Error(), "--computer") {
		t.Fatalf("an agent profile's proxy took a route: %v", err)
	}
	if _, err := runCLICtx(context.Background(), "egress-proxy", "--computer", "--listen", "127.0.0.1:0", "--route", "app.localhost"); err == nil || !strings.Contains(err.Error(), "host:port=service:port") {
		t.Fatalf("a bad route was accepted: %v", err)
	}
	if _, err := runCLICtx(context.Background(), "egress-proxy", "--listen", "256.0.0.1:99999"); err == nil {
		t.Fatal("bad listen address accepted")
	}
	// A bad entry stops the proxy before it listens.
	if _, err := runCLICtx(context.Background(), "egress-proxy", "--listen", "127.0.0.1:0", "--allow", "ok.example,https://x"); err == nil || !strings.Contains(err.Error(), "https://x") {
		t.Fatalf("bad allowlist entry accepted: %v", err)
	}
	// With an injection socket the relay listens too; a bad relay address
	// stops the proxy.
	ictx, icancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer icancel()
	if _, err := runCLICtx(ictx, "egress-proxy", "--listen", "127.0.0.1:0", "--inject-listen", "127.0.0.1:0", "--inject-socket", "/icaro-inject/inject.sock"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLICtx(context.Background(), "egress-proxy", "--listen", "127.0.0.1:0", "--inject-listen", "256.0.0.1:1", "--inject-socket", "/x.sock"); err == nil {
		t.Fatal("bad relay address accepted")
	}
}

// syncBuffer is a bytes.Buffer safe for a logger in another goroutine.
type syncBuffer struct {
	ops serial.Queue
	buf bytes.Buffer
}

func newSyncBuffer() *syncBuffer { return &syncBuffer{ops: serial.New()} }

func (b *syncBuffer) Write(p []byte) (n int, err error) {
	b.ops.Do(func() { n, err = b.buf.Write(p) })
	return n, err
}

func (b *syncBuffer) String() (s string) {
	b.ops.Do(func() { s = b.buf.String() })
	return s
}

func TestMCPBridgeOverRelay(t *testing.T) {
	daemonEnv(t)
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	tok := writeFile(t, dir, "mcp.token", "icaro-injected.S.x\n")
	restore := withStdio(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	_, err := runCLI(t, "", "mcp", "--url", srv.URL+"/mcp/", "--token-file", tok)
	out := restore()
	if err != nil || !strings.Contains(out, `"result"`) || auth != "Bearer icaro-injected.S.x" || path != "/mcp/" {
		t.Fatalf("relay bridge: %v auth=%q path=%q\n%s", err, auth, path, out)
	}
	// Under a bot turn, the bridge names it.
	t.Setenv("ICARO_TURN", "d_turn1")
	var turn string
	turnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn = r.Header.Get(mcp.HeaderTurn)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer turnSrv.Close()
	restore = withStdio(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	_, err = runCLI(t, "", "mcp", "--url", turnSrv.URL+"/mcp/", "--token-file", tok)
	if out := restore(); err != nil || turn != "d_turn1" {
		t.Fatalf("relay bridge under a turn: %v turn=%q\n%s", err, turn, out)
	}
	failCLI(t, "mcp token", "mcp", "--url", srv.URL, "--token-file", filepath.Join(dir, "missing"))
	failCLI(t, "is empty", "mcp", "--url", srv.URL, "--token-file", writeFile(t, dir, "empty", " \n"))
	failCLI(t, "token-file", "mcp", "--url", srv.URL)
}

// TestTurnHeader: the bridge names the bot turn it runs under, from its
// own environment or its nearest ancestor's, and nothing else.
func TestTurnHeader(t *testing.T) {
	proc := t.TempDir()
	proc1 := func(pid, ppid int, comm, env string) {
		dir := filepath.Join(proc, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "stat", fmt.Sprintf("%d (%s) S %d 1 1 0", pid, comm, ppid))
		if env != "" {
			writeFile(t, dir, "environ", env)
		}
	}
	// 40 (the CLI) under 30 (the turn's leader, which has ICARO_TURN)
	// under 20 (docker exec's shell).
	proc1(20, 1, "sh", "PATH=/bin\x00")
	proc1(30, 20, "sh", "PATH=/bin\x00ICARO_TURN=d_turn7\x00")
	proc1(40, 30, "claude (code) x", "PATH=/bin\x00")
	withMachine(t, func(m *machine) { m.proc = proc })

	if got := ancestorEnv(proc, 40, "ICARO_TURN"); got != "d_turn7" {
		t.Fatalf("from an ancestor: %q", got)
	}
	for name, pid := range map[string]int{"init": 1, "no turn up the tree": 20, "missing process": 99} {
		if got := ancestorEnv(proc, pid, "ICARO_TURN"); got != "" {
			t.Fatalf("%s: %q", name, got)
		}
	}
	proc1(50, 0, "bad", "")
	writeFile(t, filepath.Join(proc, "50"), "stat", "50 (bad")
	proc1(60, 0, "bad", "")
	writeFile(t, filepath.Join(proc, "60"), "stat", "60 (bad) S x")
	proc1(70, 70, "loop", "")
	for _, pid := range []int{50, 60, 70} {
		if got := ancestorEnv(proc, pid, "ICARO_TURN"); got != "" {
			t.Fatalf("pid %d: %q", pid, got)
		}
	}

	h := http.Header{}
	t.Setenv("ICARO_TURN", "d_own")
	turnHeader(h)
	if h.Get(mcp.HeaderTurn) != "d_own" {
		t.Fatalf("own environment: %v", h)
	}
	h = http.Header{}
	t.Setenv("ICARO_TURN", "not a turn")
	turnHeader(h)
	if _, ok := h[mcp.HeaderTurn]; ok {
		t.Fatalf("a malformed turn was sent: %v", h)
	}
}

func TestUpdateCommandThroughDaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			_, _ = w.Write([]byte("v9.9.9\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL)
	oldApp, oldCLI := app.Version, currentVersion
	app.Version, currentVersion = "v1.0.0", func() string { return "v1.0.0" }
	t.Cleanup(func() { app.Version, currentVersion = oldApp, oldCLI })
	startDaemon(t)

	wantCLI(t, []string{"update", "--check"}, "update available: v1.0.0 -> v9.9.9")
	wantCLI(t, []string{"update", "--skip", "v9.9.9"}, "will not offer v9.9.9 again")
	wantCLI(t, []string{"update", "--check"}, "v9.9.9 is not offered (skipped or rolled back)")
	failCLI(t, "not a release version", "update", "--skip", "soon")
	failCLI(t, "none of the others can be", "update", "--skip", "v1", "--check")
}

func TestUpdateCheckFallsBackWithChecksOff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("v9.9.9\n"))
	}))
	defer srv.Close()
	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL)
	t.Setenv("ICARO_UPDATE__CHECK", "false")
	old := currentVersion
	currentVersion = func() string { return "v1.0.0" }
	t.Cleanup(func() { currentVersion = old })
	startDaemon(t)
	// The daemon has no answer to give, so the command asks the source.
	wantCLI(t, []string{"update", "--check"}, "update available: v1.0.0 -> v9.9.9")
}

func TestPrintDaemonUpdate(t *testing.T) {
	for _, tc := range []struct {
		st   apiclient.UpdateStatus
		want []string
	}{
		{apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true,
			Install: apiclient.UpdateInstall{Mode: apiclient.UpdateModePackageManager, Command: "brew upgrade --cask icaro"}},
			[]string{"v1 -> v2", "run brew upgrade --cask icaro"}},
		{apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true,
			Install: apiclient.UpdateInstall{Mode: apiclient.UpdateModeUnsupported, Reason: "this daemon runs from a container image; pull a newer image"}},
			[]string{"v1 -> v2", "cannot update itself: this daemon runs from a container image; pull a newer image"}},
		{apiclient.UpdateStatus{Current: "v2", Latest: "v2", LastError: "offline"}, []string{"v2 is up to date", "the last check failed: offline"}},
		{apiclient.UpdateStatus{Current: "v1", Latest: "v2", Failed: "v2",
			LastInstall: apiclient.UpdateInstallRecord{Version: "v2", Outcome: apiclient.UpdateRolledBack, Error: "no answer"}},
			[]string{"v2 is not offered", "the install of v2 was rolled back: no answer"}},
		{apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true, Pending: "v2", Waiting: "a quiet moment"},
			[]string{"v2 is staged, waiting for a quiet moment"}},
	} {
		var b strings.Builder
		printDaemonUpdate(&b, &tc.st)
		for _, w := range tc.want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%+v: %q lacks %q", tc.st, b.String(), w)
			}
		}
	}
}
