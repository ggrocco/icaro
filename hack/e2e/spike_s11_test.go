//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/assist/stream"
	"icaro/internal/container"
	"icaro/internal/creds"
)

// TestSpikeS11 runs the spike S11 recorder (hack/spike-s11) against a
// real daemon and Docker, with the fake claude CLI where the spike uses a
// real login. It keeps the recorder working: turns exec'd into an
// assistant's and a bot's containers as the daemon runs them, fixtures
// the stream parser reads back with the terminal event each case wants, a
// cancel that stops the CLI's process group, a resume across a container
// restart, and timings for every turn.
func TestSpikeS11(t *testing.T) {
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
	home, err := os.MkdirTemp("/tmp", "ices11-")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "config", "icaro.yaml"), `version: 1
profiles:
  helper:
    agent: claude
    image: `+FakeAgentImage+`
    egress: []
assistant:
  profile: helper
bots:
  profiles: [helper]
previews:
  enabled: false
`)
	env := append(os.Environ(), "ICARO_HOME="+home, "ICARO_PASSWORD=e2e-password", "ICARO_CONFIG=")
	runIn := func(stdin, name string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // test binaries
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out.String())
		}
		return out.String()
	}
	t.Cleanup(func() {
		if pid, err := os.ReadFile(filepath.Join(home, "run", "icaro.pid")); err == nil {
			stopDaemon(strings.TrimSpace(string(pid)))
		}
		for _, kind := range []string{"assist", "bot"} {
			if out, err := command("docker", "ps", "-aq", "--filter", "label="+container.LabelKind+"="+kind).Output(); err == nil {
				for _, id := range strings.Fields(string(out)) {
					_ = command("docker", "rm", "-f", id).Run()
				}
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

	runIn("", bin, "init")
	runIn("", bin, "serve", "--background")
	runIn("e2e\n", bin, "login", "helper")

	fixtures := filepath.Join(home, "fixtures")
	report := filepath.Join(home, "s11.json")
	out := runIn("", "go", "run", "../spike-s11", "-icaro", bin, "-bots", "helper", "-out", fixtures,
		"-report", report, "-timing-turns", "3", "-turn-timeout", "2m")
	t.Log(out)
	raw, err := os.ReadFile(report) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	type caseReport struct {
		Name     string `json:"name"`
		Pass     bool   `json:"pass"`
		Skipped  bool   `json:"skipped"`
		Fixture  string `json:"fixture"`
		Terminal string `json:"terminal"`
		Note     string `json:"note"`
	}
	var rep struct {
		Modes []struct {
			Mode       string       `json:"mode"`
			Profile    string       `json:"profile"`
			CLIVersion string       `json:"cli_version"`
			First      []string     `json:"first"`
			Resumed    []string     `json:"resumed"`
			Cases      []caseReport `json:"cases"`
			Timing     *struct {
				Turns   int `json:"turns"`
				Session struct {
					N int `json:"n"`
				} `json:"session"`
				Pass bool `json:"pass"`
			} `json:"timing"`
			Pass bool `json:"pass"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(raw, &rep); err != nil || len(rep.Modes) != 2 {
		t.Fatalf("report: %v\n%s", err, raw)
	}
	wantCases := map[string]string{
		"chat": "text tool-limits tool tools resume restart cancel auth error ratelimit",
		"bot":  "text tool resume ratelimit",
	}
	// What each fixture's stream ends with; a cancelled turn ends with
	// none.
	wantTerminal := map[string]stream.Kind{"cancel": "", "auth": stream.KindAuthRequired, "error": stream.KindError}
	for _, m := range rep.Modes {
		if !m.Pass {
			t.Fatalf("the %s mode failed:\n%s", m.Mode, out)
		}
		if m.Profile != "helper" || m.CLIVersion != "0.0.0-fake" {
			t.Errorf("%s: profile %q, CLI version %q", m.Mode, m.Profile, m.CLIVersion)
		}
		if !slices.Contains(m.First, "--session-id") || !slices.Contains(m.Resumed, "--resume") {
			t.Errorf("%s: commands not recorded: first %q, resumed %q", m.Mode, m.First, m.Resumed)
		}
		var names []string
		for _, c := range m.Cases {
			names = append(names, c.Name)
			switch c.Name {
			case "ratelimit":
				if !c.Skipped {
					t.Errorf("%s: a rate limit without one: %+v", m.Mode, c)
				}
				continue
			case "tool-limits", "restart":
				if c.Fixture != "" {
					t.Errorf("%s: %s wrote a fixture", m.Mode, c.Name)
				}
				continue
			}
			want, ok := wantTerminal[c.Name]
			if !ok {
				want = stream.KindDone
			}
			if got := fixtureTerminal(t, c.Fixture); got != want {
				t.Errorf("%s %s: the fixture %s ends with %q, want %q", m.Mode, c.Name, c.Fixture, got, want)
			}
			if wantPath := filepath.Join(fixtures, "claude", "0.0.0-fake", m.Mode+"-"+c.Name+".jsonl"); c.Fixture != wantPath {
				t.Errorf("%s %s: fixture %q, want %q", m.Mode, c.Name, c.Fixture, wantPath)
			}
		}
		if got := strings.Join(names, " "); got != wantCases[m.Mode] {
			t.Errorf("%s: cases %q, want %q", m.Mode, got, wantCases[m.Mode])
		}
		if m.Mode == "chat" && (m.Timing == nil || !m.Timing.Pass || m.Timing.Turns != 3 || m.Timing.Session.N != 3) {
			t.Errorf("chat timing: %+v", m.Timing)
		}
	}
	// The spike removed its chat and its bot.
	if out := runIn("", bin, "bot", "list"); strings.Contains(out, "s11-") {
		t.Errorf("the spike's bot is left:\n%s", out)
	}
}

// fixtureTerminal parses a recorded fixture as TestFixtures does and
// returns the kind of the event that ended it.
func fixtureTerminal(t *testing.T, path string) stream.Kind {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	p, err := stream.New("claude")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := stream.Read(bytes.NewReader(raw), p, func(stream.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Terminal == nil {
		return ""
	}
	return sum.Terminal.Kind
}
