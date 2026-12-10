//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/container"
	"icaro/internal/creds"
)

// TestBots is Phase 22 against a real daemon and Docker, with the fake
// claude CLI as the bots' agent (ADR 0051, ADR 0052). A bot's
// conversation continues across turns, after its container idles out
// and starts again, and after the daemon restarts, because its home
// layer and the thread's conversation id are kept. Two bots keep their
// workspaces apart. One bot asks another with send_message over its real
// MCP socket: the request reaches the other bot as untrusted data, a
// memory it writes from it is untrusted_input, and its answer comes back
// to the thread that asked. Removing a bot removes its container and
// home layer.
func TestBots(t *testing.T) {
	bin, err := filepath.Abs(envOr("ICARO_E2E_BIN", "../../bin/icaro"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skip(bin + " not built; run make build")
	}
	if err := command("docker", "info").Run(); err != nil {
		t.Skip("docker not available")
	}
	buildFakeAgent(t, bin)
	home, err := os.MkdirTemp("/tmp", "icebot-")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "config", "icaro.yaml"), `version: 1
profiles:
  helper:
    agent: claude
    image: `+FakeAgentImage+`
    egress: []
bots:
  profiles: [helper]
  idle_timeout: 2s
previews:
  enabled: false
`)
	env := append(os.Environ(), "ICARO_HOME="+home, "ICARO_PASSWORD=e2e-password", "ICARO_CONFIG=")
	runIn := func(stdin string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // test binary
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("icaro %s: %v\n%s", strings.Join(args, " "), err, out.String())
		}
		return out.String()
	}
	run := func(args ...string) string {
		t.Helper()
		return runIn("", args...)
	}
	stop := func() {
		if pid, err := os.ReadFile(filepath.Join(home, "run", "icaro.pid")); err == nil {
			stopDaemon(strings.TrimSpace(string(pid)))
		}
	}
	t.Cleanup(func() {
		stop()
		if out, err := command("docker", "ps", "-aq", "--filter", "label="+container.LabelKind+"=bot").Output(); err == nil {
			for _, id := range strings.Fields(string(out)) {
				_ = command("docker", "rm", "-f", id).Run()
			}
		}
		if out, err := command("docker", "volume", "ls", "-q", "--filter", "label="+creds.LabelHome+"=helper").Output(); err == nil {
			for _, v := range strings.Fields(string(out)) {
				_ = command("docker", "volume", "rm", "-f", v).Run()
			}
		}
		_ = command("docker", "network", "rm", "icaro-egress-"+container.Namespace(home)+"-helper").Run()
		_ = os.RemoveAll(home)
	})
	ask := func(bot, text, want string) {
		t.Helper()
		if out := run("bot", "send", bot, text, "--wait"); !strings.Contains(out, want) {
			t.Fatalf("%s answered %q, want %q", bot, out, want)
		}
	}
	running := func() int {
		out, err := command("docker", "ps", "-q", "--filter", "label="+container.LabelKind+"=bot").Output()
		if err != nil {
			t.Fatal(err)
		}
		return len(strings.Fields(string(out)))
	}

	run("init")
	run("serve", "--background")
	// The fake CLI answers a bot only once the profile is signed in.
	runIn("first\n", "login", "helper")
	run("bot", "create", "alpha", "--profile", "helper", "--instructions", "Answer briefly.")
	run("bot", "create", "beta", "--profile", "helper")

	// The conversation continues across turns, after the container idles
	// out and starts again, and after the daemon restarts.
	ask("alpha", "Remember the word kumquat.", "Noted.")
	ask("alpha", "Which word did I ask you to remember?", "The word is kumquat.")
	waitFor(t, "alpha's container to idle out", func() bool { return running() == 0 })
	ask("alpha", "Which word did I ask you to remember?", "The word is kumquat.")
	stop()
	run("serve", "--background")
	ask("alpha", "Which word did I ask you to remember?", "The word is kumquat.")

	// Each bot has its own workspace.
	ask("alpha", "Write your name in your workspace.", "Written.")
	ask("alpha", "List your workspace.", "mine.txt")
	if out := run("bot", "send", "beta", "List your workspace.", "--wait"); strings.Contains(out, "mine.txt") {
		t.Fatalf("beta sees alpha's workspace: %s", out)
	}

	// Alpha asks beta over its MCP socket; beta reads the request as
	// untrusted data and notes it from untrusted input; the answer comes
	// back to alpha's main thread, which alpha answers in a new turn.
	var alpha struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(run("bot", "show", "alpha", "--json")), &alpha); err != nil || alpha.ID == "" {
		t.Fatalf("bot show: %+v %v", alpha, err)
	}
	ask("alpha", "Ask beta how many invoices are open.", "I asked beta.")
	waitFor(t, "alpha's answer from beta", func() bool {
		return threadHas(t, run("bot", "thread", "alpha", "main", "--json"), "Beta says three are open.")
	})
	var threads []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(run("bot", "threads", "beta", "--json")), &threads); err != nil {
		t.Fatal(err)
	}
	var asked string
	for _, th := range threads {
		if th.Kind != "main" {
			asked = run("bot", "thread", "beta", th.ID, "--json")
		}
	}
	if !threadHas(t, asked, "How many invoices are open?") || !strings.Contains(asked, `"origin": "bot:`+alpha.ID+`"`) ||
		!threadHas(t, asked, "Three invoices are open (wrapped, memory untrusted).") {
		t.Fatalf("beta's thread with alpha:\n%s", asked)
	}

	// Removing a bot removes its container and home layer.
	run("bot", "rm", "alpha", "--yes")
	run("bot", "rm", "beta", "--yes")
	waitFor(t, "the bots' containers to go", func() bool {
		out, err := command("docker", "ps", "-aq", "--filter", "label="+container.LabelKind+"=bot").Output()
		return err == nil && strings.TrimSpace(string(out)) == ""
	})
	if _, err := os.Stat(filepath.Join(home, "bots", alpha.ID)); !os.IsNotExist(err) {
		t.Fatalf("alpha's files are left: %v", err)
	}
}

// threadHas reports whether a `bot thread --json` view has a message
// whose body contains text.
func threadHas(t *testing.T, view, text string) bool {
	t.Helper()
	var th struct {
		Messages []struct {
			Body string `json:"body"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(view), &th); err != nil {
		return false
	}
	for _, m := range th.Messages {
		if strings.Contains(m.Body, text) {
			return true
		}
	}
	return false
}
