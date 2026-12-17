package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
)

func TestBotCommands(t *testing.T) {
	startDaemonWith(t, "version: 1\nbots:\n  profiles: [claude, codex]\n")

	failCLI(t, "--profile is required", "bot", "create", "billing")
	wantCLI(t, []string{"bot", "create", "billing", "--profile", "claude", "--display-name", "Billing", "--description", "Downloads vendor invoices", "--instructions", "Be brief."},
		"created bot billing", "under profile claude")
	failCLI(t, "already exists", "bot", "create", "billing", "--profile", "claude")
	failCLI(t, "bots.profiles", "bot", "create", "ops", "--profile", "shell")
	failCLI(t, "no computer profiles are configured", "bot", "create", "ops", "--profile", "claude", "--computer", "web")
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

// TestBotComputerCommands drives a bot's computer on a daemon without
// Docker, where computers have not started: a stopped computer can still
// be shown, stopped and reset.
func TestBotComputerCommands(t *testing.T) {
	startDaemonWith(t, "version: 1\nbots:\n  profiles: [claude]\ncomputers:\n  profiles:\n    web:\n      egress: ['*']\n      runtime: runc\n")

	failCLI(t, "not in computers.profiles (web)", "bot", "create", "scout", "--profile", "claude", "--computer", "lan")
	wantCLI(t, []string{"bot", "create", "scout", "--profile", "claude", "--computer", "web"}, "created bot scout")
	wantCLI(t, []string{"bot", "show", "scout"}, "computer:     web")
	wantCLI(t, []string{"bot", "computer", "show", "scout"}, "profile:   web", "status:    stopped", "runtime:   -", "last used: -")
	wantCLI(t, []string{"bot", "computer", "show", "scout", "--json"}, `"profile": "web"`, `"status": "stopped"`)
	wantCLI(t, []string{"bot", "computer", "stop", "scout"}, "stopped the computer of bot scout")
	if out, err := runCLI(t, "n\n", "bot", "computer", "reset", "scout"); err != nil || !strings.Contains(out, "wipe its browser profile?") || strings.Contains(out, "reset the computer") {
		t.Fatalf("reset declined: %v\n%s", err, out)
	}
	wantCLI(t, []string{"bot", "computer", "reset", "scout", "--yes"}, "reset the computer of bot scout")
	failCLI(t, "not found", "bot", "computer", "stop", "nope")

	// A computer that never ran has no tabs and an empty log (ADR 0054).
	wantCLI(t, []string{"bot", "computer", "tabs", "scout"}, "the computer of bot scout has no tabs")
	wantCLI(t, []string{"bot", "computer", "tabs", "scout", "--json"}, "[]")
	wantCLI(t, []string{"bot", "computer", "log", "scout", "--limit", "5", "--thread", "th_1"}, "the browser log of bot scout is empty")
	wantCLI(t, []string{"bot", "computer", "log", "scout", "--json"}, "[]")
	failCLI(t, "negative", "bot", "computer", "log", "scout", "--limit", "-1")
	failCLI(t, "not found", "bot", "computer", "tabs", "nope")
	failCLI(t, "not found", "bot", "computer", "log", "nope")

	// A computer that never ran has no takeover to answer (ADR 0056).
	wantCLI(t, []string{"bot", "computer", "takeover", "scout"}, "nobody has control of the computer of bot scout, and it asked for no one")
	wantCLI(t, []string{"bot", "computer", "takeover", "scout", "--json"}, "null")
	failCLI(t, "never run", "bot", "computer", "return", "scout")
	if out, err := runCLI(t, "n\n", "bot", "computer", "cancel", "scout"); err != nil || !strings.Contains(out, "cancel the delivery that asked?") || strings.Contains(out, "cancelled the") {
		t.Fatalf("cancel declined: %v\n%s", err, out)
	}
	failCLI(t, "never run", "bot", "computer", "cancel", "scout", "--yes")
	failCLI(t, "not found", "bot", "computer", "takeover", "nope")

	// Pausing stops the computer; a paused bot's computer still shows.
	wantCLI(t, []string{"bot", "pause", "scout"}, "bot scout is paused")
	wantCLI(t, []string{"bot", "computer", "show", "scout"}, "profile:   web")
	wantCLI(t, []string{"bot", "resume", "scout"}, "bot scout is active")

	wantCLI(t, []string{"bot", "edit", "scout", "--computer", ""}, "updated bot scout")
	wantCLI(t, []string{"bot", "show", "scout"}, "computer:     -")
	failCLI(t, "has no computer", "bot", "computer", "show", "scout")
	failCLI(t, "has no computer", "bot", "computer", "reset", "scout", "--yes")
	wantCLI(t, []string{"bot", "edit", "scout", "--computer", "web"}, "updated bot scout")
	wantCLI(t, []string{"bot", "rm", "scout", "--yes"}, "deleted bot scout")
}

// TestComputerPanelFormatting prints a computer's tabs and browser log.
func TestComputerPanelFormatting(t *testing.T) {
	var out strings.Builder
	printBotTabs(&out, "scout", []apiclient.BotTab{
		{Tab: "t_1", Thread: "th_1", State: "open", URL: "https://shop.example/cart", Title: "Cart"},
		{Tab: "t_2", State: "fenced"},
	})
	for _, want := range []string{"TAB", "THREAD", "t_1  th_1", "https://shop.example/cart  Cart", "t_2  -", "fenced"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("tabs: missing %q in\n%s", want, out.String())
		}
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	out.Reset()
	printBrowserLog(&out, "scout", []apiclient.BrowserLogLine{
		{Time: at, Thread: "th_1", Tool: "browser_type", Tab: "t_1", Origin: "https://shop.example", Target: "textbox Search", Text: "red socks", Outcome: "ok"},
		{Time: at, Tool: "browser_click", Step: 3, Outcome: "error: covered"},
	})
	for _, want := range []string{"TIME", "OUTCOME", at.Local().Format("2006-01-02 15:04:05"), `textbox Search "red socks"`, "browser_click (step 3)", "error: covered", "https://shop.example"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log: missing %q in\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "(step 0)") {
		t.Errorf("a call outside browser_steps shows a step:\n%s", out.String())
	}
}

// TestTakeoverFormatting prints a bot's request, a person's lease and an
// ended takeover.
func TestTakeoverFormatting(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	for _, c := range []struct {
		t    apiclient.Takeover
		want []string
	}{
		{apiclient.Takeover{Status: apiclient.TakeoverRequested, Delivery: "d_1", Tab: "t_1", Message: "Solve the captcha", CreatedAt: at},
			[]string{"waiting for a person (since " + at.Local().Format("2006-01-02 15:04") + ")", "delivery: d_1", "tab:      t_1", "message:  Solve the captcha"}},
		{apiclient.Takeover{Status: apiclient.TakeoverActive, Actor: "token:ana"}, []string{"token:ana has control", "delivery: -", "message:  -"}},
		{apiclient.Takeover{Status: apiclient.TakeoverEnded, Outcome: apiclient.TakeoverExpired}, []string{"ended (expired by -)"}},
	} {
		var out strings.Builder
		printTakeover(&out, &c.t)
		for _, want := range c.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in\n%s", want, out.String())
			}
		}
	}
}

// TestBotComputerShowFormatting prints a computer that ran and failed.
func TestBotComputerShowFormatting(t *testing.T) {
	used := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	comp := &apiclient.BotComputer{Profile: "web", Status: apiclient.ComputerStopped, Runtime: "runsc", Image: "icaro-computer@sha256:1",
		Error: "no space left", LastUsedAt: &used}
	var out strings.Builder
	printBotComputer(&out, comp)
	for _, want := range []string{"runtime:   runsc", "image:     icaro-computer@sha256:1", "last used: " + used.Local().Format("2006-01-02 15:04"), "last start failed: no space left"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

// TestBotsOff: with no profile in bots.profiles, creating a bot says how
// to turn bots on.
func TestBotsOff(t *testing.T) {
	startDaemon(t)
	failCLI(t, "bots are off", "bot", "create", "billing", "--profile", "claude")
	wantCLI(t, []string{"bot", "ls"}, "NAME")
}

// TestBotInboxCommands drives a paused bot's inbox, so its deliveries
// stay queued, then lets one run on a daemon without Docker, where the
// turn fails.
func TestBotInboxCommands(t *testing.T) {
	startDaemonWith(t, "version: 1\nbots:\n  profiles: [claude]\n")
	defer func(d time.Duration) { botPoll = d }(botPoll)
	botPoll = 10 * time.Millisecond

	wantCLI(t, []string{"bot", "create", "billing", "--profile", "claude"}, "created bot billing")
	wantCLI(t, []string{"bot", "pause", "billing"}, "bot billing is paused")

	out := wantCLI(t, []string{"bot", "send", "billing", "Download the invoices"}, "sent to bot billing in thread", "(Main) as delivery d_")
	first := strings.TrimSpace(out[strings.LastIndex(out, " ")+1:])
	wantCLI(t, []string{"bot", "send", "billing", "Renew the domain\nbefore Friday", "--thread", "new", "--json"}, `"kind": "task"`, `"title": "Renew the domain"`)
	if out, err := runCLI(t, "Pay the rent\n", "bot", "send", "billing", "-", "--thread", "new", "--title", "Rent"); err != nil || !strings.Contains(out, "(Rent) as delivery") {
		t.Fatalf("send from stdin: %v\n%s", err, out)
	}
	failCLI(t, "empty", "bot", "send", "billing", " ")
	failCLI(t, "not found", "bot", "send", "nope", "hi")

	out = wantCLI(t, []string{"bot", "threads", "billing"}, "ID", "main", "Main", "Renew the domain", "Rent", "task", "open")
	var rent string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Rent") {
			rent = strings.Fields(line)[0]
		}
	}
	wantCLI(t, []string{"bot", "threads", "billing", "--json"}, `"kind": "main"`)
	wantCLI(t, []string{"bot", "thread", "billing", "main"}, "kind=main", "status=open", "Download the invoices", "["+first+" queued]")
	wantCLI(t, []string{"bot", "thread", "billing", rent, "--json"}, `"body": "Pay the rent"`)
	failCLI(t, "not found", "bot", "thread", "billing", "t_nope")

	wantCLI(t, []string{"bot", "inbox", "billing"}, "STATUS", first, "queued", "Download the invoices", "Renew the domain …", "Pay the rent")
	wantCLI(t, []string{"bot", "inbox", "billing", "--status", "queued", "--thread", rent, "--limit", "5", "--json"}, `"body": "Pay the rent"`)
	failCLI(t, "status", "bot", "inbox", "billing", "--status", "lost")

	wantCLI(t, []string{"bot", "cancel", "billing", first}, "delivery "+first+" is cancelled")
	failCLI(t, "cannot be cancelled", "bot", "cancel", "billing", first)
	out = wantCLI(t, []string{"bot", "retry", "billing", first}, "posted delivery "+first+" again as d_", "(Main)")
	again := strings.Fields(out)[5]
	failCLI(t, "queued", "bot", "retry", "billing", again)

	if out, err := runCLI(t, "n\n", "bot", "close", "billing", rent); err != nil || !strings.Contains(out, "cancel its queued messages?") {
		t.Fatalf("close declined: %v\n%s", err, out)
	}
	wantCLI(t, []string{"bot", "close", "billing", rent, "--yes"}, "closed thread "+rent+" (Rent) of bot billing")
	failCLI(t, "never closes", "bot", "close", "billing", "main", "--yes")
	failCLI(t, "send to a new thread", "bot", "send", "billing", "more rent", "--thread", rent)
	if out := wantCLI(t, []string{"bot", "threads", "billing"}, "Main"); strings.Contains(out, "Rent") {
		t.Fatalf("closed threads are hidden without --all:\n%s", out)
	}
	wantCLI(t, []string{"bot", "threads", "billing", "--all"}, "Rent", "closed")
	wantCLI(t, []string{"bot", "inbox", "billing", "--thread", rent}, "cancelled", "Pay the rent")

	// --wait gives up with the context while the bot is paused.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if out, err := runCLICtx(ctx, "bot", "send", "billing", "Anyone there?", "--wait"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("send --wait on a paused bot: %v\n%s", err, out)
	}

	// Resumed, the bot claims its queue; without Docker its turns fail,
	// and --wait reports how.
	wantCLI(t, []string{"bot", "resume", "billing"}, "bot billing is active")
	failCLI(t, "failed", "bot", "send", "billing", "Status?", "--wait")
	out, err := runCLI(t, "", "bot", "send", "billing", "Status?", "--wait", "--json")
	if err == nil || !strings.Contains(out, `"status": "failed"`) {
		t.Fatalf("send --wait --json: %v\n%s", err, out)
	}
}

func TestBotInboxFormatting(t *testing.T) {
	if got := threadName(&apiclient.BotThread{ID: "t_1"}); got != "t_1" {
		t.Errorf("untitled thread: %q", got)
	}
	for _, c := range []struct {
		m    apiclient.BotMessage
		want string
	}{
		{apiclient.BotMessage{Role: apiclient.BotMessageReply, Origin: "bot:b_1"}, "billing"},
		{apiclient.BotMessage{Role: "in", Origin: "person", Actor: "ana"}, "ana"},
		{apiclient.BotMessage{Role: "in", Origin: "workflow:r_1/notify"}, "workflow:r_1/notify"},
		{apiclient.BotMessage{Role: "in", Origin: "bot:b_2", Actor: "triage"}, "triage (bot)"},
	} {
		if got := messageFrom("billing", &c.m); got != c.want {
			t.Errorf("messageFrom(%+v) = %q, want %q", c.m, got, c.want)
		}
	}
	for in, want := range map[string]string{
		"  ":                        "-",
		"short":                     "short",
		"one\ntwo":                  "one …",
		strings.Repeat("é", 70):     strings.Repeat("é", 9) + "…",
		"a long first line\nsecond": "a long fi…",
	} {
		if got := oneLine(in, 10); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
}
