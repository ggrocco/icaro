package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSecretCommands(t *testing.T) {
	startDaemon(t)

	restore := withStdio(t, "hunter2\n")
	out, err := runCLI(t, "", "secret", "set", "API_KEY", "--host", "api.example.com")
	restore()
	if err != nil || !strings.Contains(out, "stored API_KEY, bound to api.example.com") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	restore = withStdio(t, "plain")
	out, err = runCLI(t, "", "secret", "set", "PLAIN")
	restore()
	if err != nil || !strings.Contains(out, "not bound to any host") {
		t.Fatalf("set unbound: %v\n%s", err, out)
	}
	restore = withStdio(t, "\n")
	_, err = runCLI(t, "", "secret", "set", "EMPTY")
	restore()
	if err == nil || !strings.Contains(err.Error(), "empty value") {
		t.Fatalf("empty secret: %v", err)
	}
	restore = withStdio(t, "v")
	_, err = runCLI(t, "", "secret", "set", "bad name!")
	restore()
	if err == nil {
		t.Fatal("invalid secret name accepted")
	}

	wantCLI(t, []string{"secret", "list"}, "NAME", "API_KEY", "api.example.com", "PLAIN")
	if out, err := runCLI(t, "n\n", "secret", "rm", "API_KEY"); err != nil || !strings.Contains(out, "Delete secret API_KEY?") {
		t.Fatalf("rm declined: %v\n%s", err, out)
	}
	wantCLI(t, []string{"secret", "list"}, "API_KEY")
	if _, err := runCLI(t, "yes\n", "secret", "rm", "API_KEY"); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "secret", "rm", "PLAIN", "--yes")
	failCLI(t, "", "secret", "rm", "PLAIN", "--yes")
	if out := mustCLI(t, "secret", "list"); strings.Contains(out, "API_KEY") || strings.Contains(out, "PLAIN") {
		t.Fatalf("secrets not removed:\n%s", out)
	}
}

func TestUICommandPrintsLink(t *testing.T) {
	startDaemon(t)
	out, err := runCLI(t, "", "ui", "--print")
	if err != nil {
		t.Fatalf("ui: %v\n%s", err, out)
	}
	if !strings.Contains(out, "http://127.0.0.1:") || !strings.Contains(out, "single use, valid for") {
		t.Fatalf("ui output:\n%s", out)
	}
}

// With daemon.ui_trust_loopback the link carries no token (ADR 0034).
func TestUICommandTrustedLink(t *testing.T) {
	t.Setenv("ICARO_DAEMON__UI_TRUST_LOOPBACK", "true")
	startDaemon(t)
	out := wantCLI(t, []string{"ui", "--print"}, "/ui/\n", "no sign-in needed")
	if strings.Contains(out, "token=") {
		t.Fatalf("trusted link carries a token:\n%s", out)
	}
}

func TestMainExitCodes(t *testing.T) {
	daemonEnv(t)
	if code := Main([]string{"version"}); code != 0 {
		t.Errorf("version: %d", code)
	}
	if code := Main([]string{"version", "--long"}); code != 0 {
		t.Errorf("version --long: %d", code)
	}
	if code := Main([]string{"no-such-command"}); code != 1 {
		t.Errorf("unknown command: %d", code)
	}
	if Version() != version || Tree().Name() != "icaro" {
		t.Error("Version/Tree")
	}
	if (&ExitError{Code: 7}).Error() != "exit status 7" {
		t.Error("ExitError text")
	}
}

// A run that does not succeed makes `icaro run --wait` exit 1 through
// ExitError; Main maps it to the process exit code.
func TestRunWaitExitCode(t *testing.T) {
	startDaemon(t)
	mustCLI(t, "workflow", "apply", writeFile(t, t.TempDir(), "hello.yaml", helloYAML))
	code := make(chan int, 1)
	restore := withStdio(t, "")
	go func() { code <- Main([]string{"run", "hello", "--set", "who=x", "--wait"}) }()

	// The run stays queued (no Docker); cancel it so the wait ends.
	var id string
	deadline := time.Now().Add(10 * time.Second)
	for id == "" && time.Now().Before(deadline) {
		var runs []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(mustCLI(t, "runs", "list", "--json")), &runs) == nil && len(runs) > 0 {
			id = runs[0].ID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("run never appeared")
	}
	mustCLI(t, "runs", "cancel", id)
	select {
	case c := <-code:
		restore()
		if c != 1 {
			t.Fatalf("run --wait exit code = %d, want 1", c)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run --wait did not return")
	}

	// --json waits silently and prints the final run.
	// --json keeps the exit status: the cancelled run still exits 1.
	restore = withStdio(t, "")
	go func() { code <- Main([]string{"run", "hello", "--set", "who=y", "--wait", "--json"}) }()
	id = ""
	for deadline = time.Now().Add(10 * time.Second); id == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var runs []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(mustCLI(t, "runs", "list", "--json", "--status", "queued")), &runs) == nil && len(runs) > 0 {
			id = runs[0].ID
		}
	}
	if id == "" {
		t.Fatal("second run never appeared")
	}
	mustCLI(t, "runs", "cancel", id)
	select {
	case c := <-code:
		out := restore()
		var final struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(out), &final); err != nil || final.Status != "cancelled" {
			t.Fatalf("run --wait --json must still print the final run: %v\n%s", err, out)
		}
		if c != 1 {
			t.Fatalf("run --wait --json exit code = %d, want 1", c)
		}
	case <-time.After(15 * time.Second):
		restore()
		t.Fatal("run --wait --json did not return")
	}
}
