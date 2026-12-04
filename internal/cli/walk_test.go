package cli

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// withConsole swaps the terminal and browser for the test: edit receives
// a copy of the real console to change, and it is restored at cleanup.
func withConsole(t *testing.T, edit func(c *consoleEdges)) {
	t.Helper()
	old := console
	c := console
	edit(&c)
	console = c
	t.Cleanup(func() { console = old })
}

// leafCommands lists every runnable command of the tree with placeholder
// arguments for its required positionals (from its Use line).
func leafCommands(file string) [][]string {
	var out [][]string
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		if c.Hidden || c.Name() == "help" || c.Name() == "completion" {
			return
		}
		if c.HasSubCommands() {
			for _, s := range c.Commands() {
				walk(s, append(append([]string{}, path...), s.Name()))
			}
			return
		}
		if c.RunE == nil {
			return
		}
		args := append([]string{}, path...)
		for _, tok := range strings.Fields(c.Use)[1:] {
			if strings.HasPrefix(tok, "[") || strings.HasPrefix(tok, "-") {
				break
			}
			if strings.Contains(tok, "FILE") || strings.Contains(tok, "PATH") {
				args = append(args, file)
			} else {
				args = append(args, "x")
			}
		}
		out = append(out, args)
	}
	walk(Tree(), nil)
	return out
}

// offline are the commands that answer without the daemon.
var offline = map[string]bool{"version": true, "memory project": true}

// TestEveryCommandReportsAnUnreachableDaemon walks the whole tree. Without
// a token every API-client command stops before it calls the daemon; with
// one, against a daemon that refuses every request, each reports the
// refusal instead of printing as if it had worked. A command that fails
// its own argument checks first fails the same way both times.
func TestEveryCommandReportsAnUnreachableDaemon(t *testing.T) {
	file := writeFile(t, t.TempDir(), "wf.yaml", "name: x\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"refused by the test daemon"}`))
	}))
	defer srv.Close()
	daemonEnv(t)
	// Secrets come from piped stdin, and every confirmation is accepted.
	withConsole(t, func(c *consoleEdges) {
		c.isTerminal = func(*os.File) bool { return false }
	})
	t.Setenv("ICARO_DAEMON__URL", srv.URL)
	cmds := leafCommands(file)
	if len(cmds) < 50 {
		t.Fatalf("only %d commands found", len(cmds))
	}
	for _, args := range cmds {
		name := strings.Join(args, " ")
		t.Run(name, func(t *testing.T) {
			t.Setenv("ICARO_DAEMON__TOKEN", "")
			withStdio(t, "secret-value\n")
			out, noToken := runCLI(t, "y\n", args...)
			if offline[name] || offline[strings.Join(args[:min(2, len(args))], " ")] {
				if noToken != nil {
					t.Fatalf("offline command failed: %v\n%s", noToken, out)
				}
				return
			}
			if noToken == nil {
				t.Fatalf("succeeded without a token:\n%s", out)
			}
			t.Setenv("ICARO_DAEMON__TOKEN", "tok")
			withStdio(t, "secret-value\n")
			out, refused := runCLI(t, "y\n", args...)
			switch {
			case refused == nil:
				t.Fatalf("succeeded against a refusing daemon:\n%s", out)
			case strings.Contains(noToken.Error(), "no token"):
				if !strings.Contains(refused.Error()+out, "refused by the test daemon") {
					t.Errorf("error %q does not report the refusal\n%s", refused, out)
				}
			case refused.Error() != noToken.Error():
				t.Errorf("argument check differs: %q, then %q", noToken, refused)
			}
		})
	}
}

func TestReadSecretOnATerminal(t *testing.T) {
	var stty []string
	withConsole(t, func(c *consoleEdges) {
		c.isTerminal = func(*os.File) bool { return true }
		c.stty = func(arg string) error { stty = append(stty, arg); return nil }
	})
	withStdio(t, "s3cret\r\nignored\n")
	var stderr strings.Builder
	got, err := ReadSecret("Value: ", &stderr)
	if err != nil || got != "s3cret" {
		t.Fatalf("got %q, %v", got, err)
	}
	if strings.Join(stty, ",") != "-echo,echo" || stderr.String() != "Value: \n" {
		t.Errorf("stty %v, stderr %q", stty, stderr.String())
	}

	// Echo that cannot be turned off stops before reading.
	withConsole(t, func(c *consoleEdges) { c.stty = func(string) error { return errors.New("no tty") } })
	if _, err := ReadSecret("Value: ", &stderr); err == nil || !strings.Contains(err.Error(), "disable echo: no tty") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadSecretFromAPipe(t *testing.T) {
	withConsole(t, func(c *consoleEdges) { c.isTerminal = func(*os.File) bool { return false } })
	withStdio(t, "line one\nline two\n")
	got, err := ReadSecret("Value: ", io.Discard)
	if err != nil || got != "line one\nline two" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestConfirmRefusesAPipedFile(t *testing.T) {
	withConsole(t, func(c *consoleEdges) { c.isTerminal = func(*os.File) bool { return false } })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	if _, err := Confirm(r, io.Discard, "Go?"); err == nil || !strings.Contains(err.Error(), "pass --yes") {
		t.Fatalf("err = %v", err)
	}
	withConsole(t, func(c *consoleEdges) { c.isTerminal = func(*os.File) bool { return true } })
	_, _ = w.WriteString("YES\n")
	if ok, err := Confirm(r, io.Discard, "Go?"); err != nil || !ok {
		t.Fatalf("terminal yes: %v %v", ok, err)
	}
}

func TestOpenBrowserRunsTheDesktopOpener(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the opener is a shell script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := openBrowser("http://127.0.0.1:1/"); err == nil {
		t.Fatal("opened a browser with no opener on PATH")
	}
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
	if err := openBrowser("http://127.0.0.1:1/"); err != nil {
		t.Fatal(err)
	}
}

func TestSecretCommandsStopWhenStdinFails(t *testing.T) {
	fakeAPI(t, map[string]string{})
	withConsole(t, func(c *consoleEdges) { c.isTerminal = func(*os.File) bool { return false } })
	for _, args := range [][]string{{"secret", "set", "k"}, {"host", "login", "h", "http://127.0.0.1:1"}, {"vault", "set", "v"}} {
		withStdio(t, "")
		_ = os.Stdin.Close()
		failCLI(t, "file already closed", args...)
	}
}

func TestSessionCommandsShowTheSession(t *testing.T) {
	fakeAPI(t, map[string]string{
		"POST /api/v1/sessions":         `{"id":"s1","profile":"claude","status":"queued","worktree_path":"/w"}`,
		"POST /api/v1/sessions/s1/stop": `{"id":"s1","profile":"claude","status":"stopped","worktree_path":"/w"}`,
		"GET /api/v1/projects":          `{"projects":[{"name":"icaro","root_path":"/src/icaro","remote":""}]}`,
	})
	out := wantCLI(t, []string{"session", "create", "feat", "--repo", t.TempDir()}, "s1", "queued: the active-session cap is reached")
	if !strings.Contains(out, "claude") {
		t.Errorf("create:\n%s", out)
	}
	wantCLI(t, []string{"session", "create", "--json"}, `"id": "s1"`)
	wantCLI(t, []string{"session", "stop", "s1"}, "stopped")
	wantCLI(t, []string{"session", "projects"}, "icaro", "/src/icaro", "-")
}

func TestUIOpensTheBrowser(t *testing.T) {
	fakeAPI(t, map[string]string{
		"POST /api/v1/ui/link": `{"url":"http://127.0.0.1:8787/#t=abc","expires_in_seconds":60}`,
	})
	var opened []string
	withConsole(t, func(c *consoleEdges) {
		c.open = func(u string) error { opened = append(opened, u); return errors.New("no display") }
	})
	wantCLI(t, []string{"ui"}, "http://127.0.0.1:8787/#t=abc", "single use, valid for 60s")
	if len(opened) != 1 || opened[0] != "http://127.0.0.1:8787/#t=abc" {
		t.Fatalf("opened %v", opened)
	}
}

func TestSttyNeedsATerminal(t *testing.T) {
	withStdio(t, "")
	if err := stty("echo"); err == nil {
		t.Error("stty worked on a pipe")
	}
}

func TestRunLogsPrintsEveryStepThatRan(t *testing.T) {
	fakeAPI(t, map[string]string{
		"GET /api/v1/runs/r1": `{"id":"r1","status":"succeeded","steps":[` +
			`{"id":"build","attempt":1},{"id":"skipped","attempt":0},{"id":"test","attempt":2}]}`,
		"GET /api/v1/runs/r1/steps/build/logs": "compiling\n",
		"GET /api/v1/runs/r1/steps/test/logs":  "ok\n",
	})
	out := wantCLI(t, []string{"runs", "logs", "r1"}, "[build] compiling", "[test] ok")
	if strings.Contains(out, "skipped") {
		t.Errorf("printed a step that never ran:\n%s", out)
	}
	if out := mustCLI(t, "runs", "logs", "r1", "test"); out != "ok\n" {
		t.Errorf("one step: %q", out)
	}
	failCLI(t, "not found", "runs", "logs", "r1", "deploy")
}

func TestPreviewUpAndDown(t *testing.T) {
	fakeAPI(t, map[string]string{
		"POST /api/v1/previews/up":   `{"status":"running","worktree_path":"/w","url":"http://w.localhost"}`,
		"POST /api/v1/previews/down": `{"status":"stopped","worktree_path":"/w"}`,
	})
	dir := t.TempDir()
	wantCLI(t, []string{"preview", "up", dir}, "running", "http://w.localhost")
	wantCLI(t, []string{"preview", "up", dir, "--json"}, `"status": "running"`)
	wantCLI(t, []string{"preview", "down", dir}, "stopped")
	wantCLI(t, []string{"preview", "down", dir, "--json"}, `"status": "stopped"`)

	fakeAPI(t, map[string]string{
		"POST /api/v1/previews/up": `{"status":"failed","worktree_path":"/w","error":"port in use"}`,
	})
	failCLI(t, "preview is failed", "preview", "up", dir)
}
