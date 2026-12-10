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

// TestSpikeS16 runs the spike S16 harness (hack/spike-s16) against a real
// daemon and Docker, with the fake claude CLI where the spike uses a real
// login. It keeps the harness working, and checks end to end that a
// bot's conversation survives a container stop, a daemon restart, a login
// that re-seeds the profile, and reset-login. The fake CLI writes its
// login back on every turn, as a CLI refreshing its token does, so the
// bot keeps the first login across the re-seed, and reset-login gives it
// the second.
func TestSpikeS16(t *testing.T) {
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
	home, err := os.MkdirTemp("/tmp", "ices16-")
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
previews:
  enabled: false
`)
	env := append(os.Environ(), "ICARO_HOME="+home, "ICARO_PASSWORD=e2e-password", "ICARO_CONFIG=")
	runIn := func(stdin, name string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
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

	runIn("", bin, "init")
	runIn("", bin, "serve", "--background")
	runIn("first\n", bin, "login", "helper")

	// The re-seed case reads the second login from the spike's stdin.
	report := filepath.Join(home, "s16.json")
	out := runIn("second\n", "go", "run", "../spike-s16", "-icaro", bin, "-profiles", "helper", "-out", report, "-keep", "-turn-timeout", "2m")
	raw, err := os.ReadFile(report) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var rep struct {
		Profiles []struct {
			Pass  bool   `json:"pass"`
			Bot   string `json:"bot"`
			BotID string `json:"bot_id"`
			Home  string `json:"home"`
			Cases []struct {
				Name string `json:"name"`
				Pass bool   `json:"pass"`
				Note string `json:"note"`
			} `json:"cases"`
			Layer []struct {
				Path       string `json:"path"`
				Credential bool   `json:"credential"`
				Removed    bool   `json:"removed"`
			} `json:"layer"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &rep); err != nil || len(rep.Profiles) != 1 {
		t.Fatalf("report: %v\n%s", err, raw)
	}
	p := rep.Profiles[0]
	if !p.Pass {
		t.Fatalf("the spike failed:\n%s", out)
	}
	var names []string
	for _, c := range p.Cases {
		names = append(names, c.Name)
		if c.Name == "re-seed" && strings.Contains(c.Note, "reset-login") {
			t.Errorf("the re-seed needed reset-login: %s", c.Note)
		}
	}
	if got, want := strings.Join(names, " "), "first-turn same-container container-restart daemon-upgrade re-seed reset-login"; got != want {
		t.Fatalf("cases %q, want %q", got, want)
	}
	listed := false
	for _, f := range p.Layer {
		if f.Path == ".claude/.credentials.json" && f.Credential && !f.Removed {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("the layer's login is not listed as a credential: %+v", p.Layer)
	}

	// After reset-login the bot's layer holds the profile's second login.
	layer := filepath.Join(home, "bots", p.BotID, "home", "upper")
	if p.Home == "copy" {
		layer = filepath.Join(home, "bots", p.BotID, "home", "home")
	}
	login, err := os.ReadFile(filepath.Join(layer, ".claude", ".credentials.json")) //nolint:gosec // the test's own home
	if err != nil || !strings.Contains(string(login), `"account":"second"`) {
		t.Fatalf("the bot's login after reset-login: %q %v", login, err)
	}
	runIn("", bin, "bot", "rm", p.Bot, "--yes")
}
