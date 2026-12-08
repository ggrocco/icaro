package app

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"icaro/internal/bots"
	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/doctor"
	"icaro/internal/inject"
	"icaro/internal/mcp"
	"icaro/internal/session"
	"icaro/internal/store"
)

func injectConfig(c *config.Config) {
	p := c.Profiles["claude"]
	p.Inject = map[string]string{"anthropic": "anthropic-key"}
	c.Profiles["claude"] = p
	q := c.Profiles["codex"]
	q.Inject = map[string]string{"openai": "openai-key"}
	c.Profiles["codex"] = q
}

func TestInjectWiring(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), injectConfig)
	runDir := a.Layout.RunDir()
	if got := a.Egress.InjectDir("claude"); got != container.InjectSocketDir(runDir, "claude") {
		t.Fatalf("claude: %q", got)
	}
	if got := a.Egress.InjectDir("shell"); got != "" {
		t.Fatalf("a profile without inject must not get the socket: %q", got)
	}
	if a.Egress.InjectUser != a.Sessions.User() {
		t.Fatalf("the relay must run as the session user: %q", a.Egress.InjectUser)
	}
	found := false
	for _, c := range a.components {
		found = found || c.Name() == "inject"
	}
	if !found {
		t.Fatal("the injector is not a daemon component")
	}
	if p := InjectSocketPath(a.Cfg, "claude"); !strings.HasPrefix(p, runDir) || !strings.HasSuffix(p, "/inject/claude/inject.sock") {
		t.Fatal(p)
	}
	findCheck(t, a.Checks(), "credential injection")
}

func TestNoInjectWiring(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), nil)
	if a.Egress.InjectDir != nil {
		t.Fatal("no profile injects, so no proxy relays")
	}
	for _, c := range a.components {
		if c.Name() == "inject" {
			t.Fatal("injector started without an injecting profile")
		}
	}
	if r := run(t, InjectCheck(a.Cfg, a.Store)); r.Severity != doctor.OK || !strings.Contains(r.Detail, "no profile") {
		t.Fatalf("%+v", r)
	}
}

func TestInjectCheck(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), injectConfig)
	ctx := context.Background()
	check := InjectCheck(a.Cfg, a.Store)
	r := run(t, check)
	if r.Severity != doctor.Warning || !strings.Contains(r.Detail, "secret anthropic-key, which does not exist") ||
		!strings.Contains(r.Detail, "icaro secret set openai-key --host api.openai.com") {
		t.Fatalf("missing secrets: %+v", r)
	}
	if err := a.Secrets.Set(ctx, "anthropic-key", "sk-ant-x", []string{"api.anthropic.com"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Secrets.Set(ctx, "openai-key", "sk-x", nil); err != nil {
		t.Fatal(err)
	}
	r = run(t, check)
	if r.Severity != doctor.Warning || strings.Contains(r.Detail, "anthropic-key") || !strings.Contains(r.Detail, "openai-key is not bound to api.openai.com") {
		t.Fatalf("unbound secret: %+v", r)
	}
	if err := a.Secrets.Set(ctx, "openai-key", "sk-x", []string{"api.openai.com"}); err != nil {
		t.Fatal(err)
	}
	if r := run(t, check); r.Severity != doctor.OK || !strings.Contains(r.Detail, "claude, codex") {
		t.Fatalf("all good: %+v", r)
	}
	// A home so long the socket cannot be created.
	long := *a.Cfg
	long.Home = "/" + strings.Repeat("h", 80)
	if r := run(t, InjectCheck(&long, a.Store)); r.Severity != doctor.Warning || !strings.Contains(r.Detail, "Unix limit") {
		t.Fatalf("long home: %+v", r)
	}
	_ = a.Store.Close()
	if r := run(t, check); r.Severity != doctor.Error {
		t.Fatalf("closed store: %+v", r)
	}
}

// TestMicroVMRelayWiring: a Kata profile gets the relay without
// injecting anything, and the relay serves session MCP (ADR 0048).
func TestMicroVMRelayWiring(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), func(c *config.Config) {
		p := c.Profiles["claude"]
		p.Runtime = "io.containerd.kata.v2"
		c.Profiles["claude"] = p
		c.Bots.Profiles = []string{"claude"}
	})
	if got := a.Egress.InjectDir("claude"); got == "" {
		t.Fatal("a microVM profile needs the relay")
	}
	if got := a.Egress.InjectDir("codex"); got != "" {
		t.Fatalf("codex: %q", got)
	}
	if p := RelayProfiles(a.Cfg); len(p) != 1 || len(p["claude"]) != 0 {
		t.Fatalf("%v", p)
	}
	if r := run(t, InjectCheck(a.Cfg, a.Store)); r.Severity != doctor.OK || !strings.Contains(r.Detail, "no profile") {
		t.Fatalf("relay-only profiles inject nothing: %+v", r)
	}
	ctx := context.Background()
	rm := relayMCP{a}
	if _, err := rm.SessionMCP(ctx, "NOPE"); err == nil {
		t.Fatal("unknown session")
	}
	// A bot session's relay serves the bot server (ADR 0052).
	b, err := a.Bots.Create(ctx, "ana", bots.CreateRequest{Name: "vm", Profile: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	// The test app runs no session loop: the bot's session row stands in.
	s := &store.SessionRow{ID: store.NewID(), Kind: session.KindBot, Profile: "claude", BotID: b.ID, Status: session.StatusRunning}
	if err := a.Store.CreateSession(ctx, s); err != nil {
		t.Fatal(err)
	}
	h, err := rm.SessionMCP(ctx, s.ID)
	if err != nil {
		t.Fatalf("bot relay: %v", err)
	}
	// It serves the bot's memory and the bot tools, and nothing of a
	// coding session's server (no vault or authoring tools).
	hs := httptest.NewServer(h)
	defer hs.Close()
	c := mcp.HTTPClient(hs.Client(), hs.URL, nil)
	ir, err := c.Initialize(ctx)
	if err != nil || ir.Instructions != bots.BotInstructions {
		t.Fatalf("%+v %v", ir, err)
	}
	listed, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range listed {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	if want := []string{"interrupt", "list_bots", "memory_provenance", "memory_query", "memory_write", "send_message"}; !slices.Equal(names, want) {
		t.Fatalf("bot tools %v, want %v", names, want)
	}
	mem, tools := a.Memory, a.BotTools
	a.Memory = nil
	if h, err := rm.SessionMCP(ctx, s.ID); err != nil || h == nil {
		t.Fatalf("a bot's server does not need the memory facet wired: %v", err)
	}
	a.BotTools = nil
	if _, err := rm.SessionMCP(ctx, "NOPE"); !errors.Is(err, inject.ErrNoMCP) {
		t.Fatal(err)
	}
	a.Memory = mem
	if _, err := rm.SessionMCP(ctx, s.ID); !errors.Is(err, inject.ErrNoMCP) {
		t.Fatalf("no bot tools: %v", err)
	}
	a.BotTools = tools
	a.Memory = nil
	if _, err := rm.SessionMCP(ctx, "NOPE"); err == nil || errors.Is(err, inject.ErrNoMCP) {
		t.Fatalf("with bot tools, an unknown session is looked up: %v", err)
	}
	a.Memory = mem
}
