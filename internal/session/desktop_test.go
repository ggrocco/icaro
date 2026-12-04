package session

import (
	"context"
	"strings"
	"testing"

	"icaro/internal/config"
)

// TestDesktopSession: a desktop profile's session runs the desktop
// launcher with a large /dev/shm, and its agent gets the browser MCP
// server and a preamble naming the browser and the vault tools.
func TestDesktopSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	ctx := context.Background()
	e.cfg.Profiles["browser"] = config.ProfileConfig{Agent: "claude", Image: config.DefaultBrowserImage, Egress: []string{},
		Desktop: &config.DesktopConfig{Enabled: true, Resolution: "1280x800"}}
	s, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "browse", Profile: "browser"})
	if err != nil || s.Status != StatusRunning {
		t.Fatalf("%+v %v", s, err)
	}
	spec := e.eng.spec(s.ContainerID)
	if strings.Join(spec.Entrypoint, " ") != "icaro-desktop" || spec.HostConfig.ShmSize != config.DefaultDesktopShmMB<<20 ||
		!contains(spec.Env, "ICARO_DESKTOP_RESOLUTION=1280x800") {
		t.Fatalf("%v %d %v", spec.Entrypoint, spec.HostConfig.ShmSize, spec.Env)
	}
	cj, _, _ := e.m.o.Homes.Read("browser", s.ID, ".claude.json")
	if !strings.Contains(string(cj), "playwright-mcp") || !strings.Contains(string(cj), "/icaro/mcp.sock") {
		t.Fatalf("%s", cj)
	}
	md, _, _ := e.m.o.Homes.Read("browser", s.ID, ".claude/CLAUDE.md")
	if !strings.Contains(string(md), "vault_get") || !strings.Contains(string(md), e.cfg.Memory.Preamble[:20]) {
		t.Fatalf("%s", md)
	}

	plain, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if ps := e.eng.spec(plain.ContainerID); ps.HostConfig.ShmSize != 0 || strings.Join(ps.Entrypoint, " ") == "icaro-desktop" {
		t.Fatalf("%+v", ps)
	}
	pj, _, _ := e.m.o.Homes.Read("claude", plain.ID, ".claude.json")
	if strings.Contains(string(pj), "playwright-mcp") {
		t.Fatalf("%s", pj)
	}
}
