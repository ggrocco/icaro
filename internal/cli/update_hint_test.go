package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/paths"
)

const availableUpdate = `{"current":"v1.0.0","latest":"v1.1.0","available":true,"install":{"mode":"self"}}`

func TestUpdateHint(t *testing.T) {
	fakeAPI(t, map[string]string{
		"GET /api/v1/workflows": `{"workflows":[]}`,
		"GET /api/v1/update":    availableUpdate,
	})
	tty := true
	withConsole(t, func(c *consoleEdges) { c.isTerminal = func(*os.File) bool { return tty } })

	out, err := runCLI(t, "", "workflow", "list")
	if err != nil || !strings.Contains(out, "icaro v1.1.0 is available (you run v1.0.0): run icaro update --yes") {
		t.Fatalf("first command of the day: %v\n%s", err, out)
	}
	// Once a day.
	if out, _ := runCLI(t, "", "workflow", "list"); strings.Contains(out, "available") {
		t.Fatalf("second hint the same day:\n%s", out)
	}
	cfg := mustClientConfig(t)
	stamp := filepath.Join(cfg.Layout().RunDir(), "update-hint")
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatal(err)
	}
	// Never with --json, nor off a terminal; neither spends the day's hint.
	if out, _ := runCLI(t, "", "workflow", "list", "--json"); strings.Contains(out, "available") {
		t.Fatalf("hint with --json:\n%s", out)
	}
	tty = false
	if out, _ := runCLI(t, "", "workflow", "list"); strings.Contains(out, "available") {
		t.Fatalf("hint off a terminal:\n%s", out)
	}
	tty = true
	if out, _ := runCLI(t, "", "workflow", "list"); !strings.Contains(out, "available") {
		t.Fatalf("a day later:\n%s", out)
	}
	// A command that never reached the daemon prints nothing.
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatal(err)
	}
	if out, _ := runCLI(t, "", "version"); strings.Contains(out, "available") {
		t.Fatalf("hint after a local command:\n%s", out)
	}
}

func TestUpdateHintDaemonWithoutUpdates(t *testing.T) {
	// An older daemon has no update route: nothing is printed.
	fakeAPI(t, map[string]string{"GET /api/v1/workflows": `{"workflows":[]}`})
	withConsole(t, func(c *consoleEdges) { c.isTerminal = func(*os.File) bool { return true } })
	if out, err := runCLI(t, "", "workflow", "list"); err != nil || strings.Contains(out, "available") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestWriteUpdateHint(t *testing.T) {
	for _, tc := range []struct {
		st   apiclient.UpdateStatus
		want string
	}{
		{apiclient.UpdateStatus{Available: false}, ""},
		{apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true,
			Install: apiclient.UpdateInstall{Mode: apiclient.UpdateModePackageManager, Command: "brew upgrade --cask icaro"}},
			"icaro v2 is available (you run v1): run brew upgrade --cask icaro\n"},
		{apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true,
			Install: apiclient.UpdateInstall{Mode: apiclient.UpdateModeUnsupported, Reason: "the daemon cannot write /opt"}},
			"icaro v2 is available (you run v1): the daemon cannot write /opt\n"},
	} {
		var b strings.Builder
		writeUpdateHint(&b, &tc.st)
		if b.String() != tc.want {
			t.Errorf("%q, want %q", b.String(), tc.want)
		}
	}
}

func mustClientConfig(t *testing.T) interface{ Layout() paths.Layout } {
	t.Helper()
	cfg, err := (&Options{}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
