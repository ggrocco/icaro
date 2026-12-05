package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBotCommands(t *testing.T) {
	startDaemonWith(t, "version: 1\nbots:\n  profiles: [claude, codex]\n")

	failCLI(t, "--profile is required", "bot", "create", "billing")
	wantCLI(t, []string{"bot", "create", "billing", "--profile", "claude", "--display-name", "Billing", "--description", "Downloads vendor invoices", "--instructions", "Be brief."},
		"created bot billing", "under profile claude")
	failCLI(t, "already exists", "bot", "create", "billing", "--profile", "claude")
	failCLI(t, "bots.profiles", "bot", "create", "ops", "--profile", "shell")
	failCLI(t, "not both", "bot", "create", "ops", "--profile", "claude", "--instructions", "a", "--instructions-file", "b")
	failCLI(t, "no such file", "bot", "create", "ops", "--profile", "claude", "--instructions-file", filepath.Join(t.TempDir(), "missing.md"))

	// Instructions from a file and from stdin.
	file := filepath.Join(t.TempDir(), "support.md")
	if err := os.WriteFile(file, []byte("Answer in one paragraph.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantCLI(t, []string{"bot", "create", "support", "--profile", "codex", "--instructions-file", file}, "created bot support")
	if out, err := runCLI(t, "Track every order.\n", "bot", "create", "orders", "--profile", "claude", "--instructions-file", "-"); err != nil || !strings.Contains(out, "created bot orders") {
		t.Fatalf("stdin instructions: %v\n%s", err, out)
	}

	wantCLI(t, []string{"bot", "ls"}, "NAME", "billing", "active", "claude", "Downloads vendor invoices", "orders", "support", "codex")
	wantCLI(t, []string{"bot", "list", "--json"}, `"name": "billing"`, `"instructions": "Be brief."`)
	wantCLI(t, []string{"bot", "show", "support"}, "profile:      codex", "Answer in one paragraph.")
	wantCLI(t, []string{"bot", "show", "orders", "--json"}, `"instructions": "Track every order.\n"`)
	failCLI(t, "not found", "bot", "show", "nope")

	failCLI(t, "nothing to change", "bot", "edit", "billing")
	wantCLI(t, []string{"bot", "edit", "billing", "--profile", "codex", "--description", "Vendor invoices", "--instructions", "Check twice."}, "updated bot billing")
	wantCLI(t, []string{"bot", "show", "billing"}, "profile:      codex", "Vendor invoices", "Check twice.")
	if out, err := runCLI(t, "Only new orders.", "bot", "edit", "orders", "--instructions-file", "-"); err != nil || !strings.Contains(out, "updated bot orders") {
		t.Fatalf("edit from stdin: %v\n%s", err, out)
	}
	wantCLI(t, []string{"bot", "show", "orders"}, "Only new orders.")
	failCLI(t, "bots.profiles", "bot", "edit", "billing", "--profile", "shell")
	failCLI(t, "not both", "bot", "edit", "billing", "--instructions", "a", "--instructions-file", "b")

	wantCLI(t, []string{"bot", "pause", "support"}, "bot support is paused")
	wantCLI(t, []string{"bot", "resume", "support"}, "bot support is active")
	wantCLI(t, []string{"bot", "archive", "support"}, "bot support is archived")
	failCLI(t, "archived", "bot", "resume", "support")
	failCLI(t, "read-only", "bot", "edit", "support", "--description", "x")
	if out := wantCLI(t, []string{"bot", "ls"}, "billing"); strings.Contains(out, "support") {
		t.Fatalf("archived bots are hidden without --all:\n%s", out)
	}
	wantCLI(t, []string{"bot", "ls", "--all"}, "support", "archived")

	if out, err := runCLI(t, "n\n", "bot", "reset-login", "billing"); err != nil || !strings.Contains(out, "reset its login?") {
		t.Fatalf("reset-login declined: %v\n%s", err, out)
	}
	wantCLI(t, []string{"bot", "reset-login", "billing", "--yes"}, "bot billing had no login of its own")
	failCLI(t, "read-only", "bot", "reset-login", "support", "--yes")

	if out, err := runCLI(t, "n\n", "bot", "rm", "billing"); err != nil || !strings.Contains(out, "Delete bot billing with its transcripts and workspace?") {
		t.Fatalf("rm declined: %v\n%s", err, out)
	}
	wantCLI(t, []string{"bot", "show", "billing"}, "billing")
	wantCLI(t, []string{"bot", "rm", "billing", "--yes"}, "deleted bot billing")
	failCLI(t, "not found", "bot", "rm", "billing", "--yes")
	failCLI(t, "not found", "bot", "pause", "billing")
}

// TestBotsOff: with no profile in bots.profiles, creating a bot says how
// to turn bots on.
func TestBotsOff(t *testing.T) {
	startDaemon(t)
	failCLI(t, "bots are off", "bot", "create", "billing", "--profile", "claude")
	wantCLI(t, []string{"bot", "ls"}, "NAME")
}
