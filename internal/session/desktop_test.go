package session

import (
	"context"
	"slices"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/creds"
)

// TestDesktopSession: a desktop profile's session gets a computer, not a
// browser in its own container (ADR 0053, settled question 3). The agent
// container runs the profile's image as an ordinary one, with no desktop
// launcher, display or large /dev/shm; the agent has no browser MCP
// server, and its preamble names the browser tools. A profile that still
// names the agent-browser image runs it the same way.
func TestDesktopSession(t *testing.T) {
	t.Parallel()
	hook := &fakeComputers{}
	e := newEnv(t, 4, func(o *Options) { o.Computers = hook })
	ctx := context.Background()
	e.cfg.Profiles["browser"] = config.ProfileConfig{Agent: "claude", Image: config.RetiredBrowserImage, Egress: []string{},
		Desktop: &config.DesktopConfig{Enabled: true, Resolution: "1280x800"}}
	s, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "browse", Profile: "browser"})
	if err != nil || s.Status != StatusRunning {
		t.Fatalf("%+v %v", s, err)
	}
	spec := e.eng.spec(s.ContainerID)
	if !strings.HasPrefix(spec.Image, config.RetiredBrowserImage) || !slices.Equal(spec.Entrypoint, container.KeepAlive) || spec.HostConfig.ShmSize != 0 {
		t.Fatalf("%s %v %d", spec.Image, spec.Entrypoint, spec.HostConfig.ShmSize)
	}
	for _, env := range spec.Env {
		if strings.HasPrefix(env, "ICARO_DESKTOP") || strings.HasPrefix(env, "DISPLAY=") {
			t.Fatalf("%v", spec.Env)
		}
	}
	cj, _, _ := e.m.o.Homes.Read("browser", s.ID, ".claude.json")
	if strings.Contains(string(cj), "playwright-mcp") || strings.Contains(string(cj), `"browser"`) || !strings.Contains(string(cj), "/icaro/mcp.sock") {
		t.Fatalf("%s", cj)
	}
	md, _, _ := e.m.o.Homes.Read("browser", s.ID, ".claude/CLAUDE.md")
	if !strings.Contains(string(md), creds.ComputerPreamble[:40]) || !strings.Contains(string(md), e.cfg.Memory.Preamble[:20]) {
		t.Fatalf("%s", md)
	}

	// A layer written while the browser ran in the agent's container
	// loses that browser server at the next start.
	if _, err := e.m.Stop(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if got := hook.take(); !slices.Equal(got, []string{"stopped " + s.ID}) {
		t.Fatalf("a desktop session's computer stops with it: %v", got)
	}
	stale := `{"mcpServers":{"browser":{"type":"stdio","command":"playwright-mcp","args":["--cdp-endpoint","http://127.0.0.1:9222"]},"mine":{"command":"m"}}}`
	if err := e.m.o.Homes.Write("browser", s.ID, ".claude.json", []byte(stale)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Start(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	cj, _, _ = e.m.o.Homes.Read("browser", s.ID, ".claude.json")
	if strings.Contains(string(cj), "playwright-mcp") || !strings.Contains(string(cj), `"mine"`) || !strings.Contains(string(cj), "/icaro/mcp.sock") {
		t.Fatalf("%s", cj)
	}

	// A session with neither a desktop nor a computer is told of none.
	plain, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	pmd, _, _ := e.m.o.Homes.Read("claude", plain.ID, ".claude/CLAUDE.md")
	if strings.Contains(string(pmd), "browser_tabs") {
		t.Fatalf("%s", pmd)
	}
	if _, err := e.m.Stop(ctx, plain.ID); err != nil {
		t.Fatal(err)
	}
	if got := hook.take(); len(got) != 0 {
		t.Fatalf("a session without a computer tells the computers nothing: %v", got)
	}
}
