package session

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestMicroVMSessionMCPOverRelay: an agent session on a Kata runtime
// gets no MCP socket (it cannot cross virtiofs); its agent config runs
// the relay bridge with a token file, the token authorizes on the relay,
// and MCPIdentity scopes it like the socket would (ADR 0048).
func TestMicroVMSessionMCPOverRelay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, 4, func(o *Options) {
		p := o.Config.Profiles["claude"]
		p.Runtime = "io.containerd.kata.v2"
		o.Config.Profiles["claude"] = p
		o.Egress = relayEgress{relay: true}
	})
	s, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "vm"})
	if err != nil || s.Status != StatusRunning {
		t.Fatalf("%+v %v", s, err)
	}
	spec := e.eng.spec(s.ContainerID)
	if !contains(spec.Env, "ICARO_MICROVM=1") || envValue(spec.Env, "ANTHROPIC_API_KEY") != "" {
		t.Fatalf("%v", spec.Env)
	}
	cj, _, _ := e.m.o.Homes.Read("claude", s.ID, ".claude.json")
	if !strings.Contains(string(cj), "http://icaro-egress:3129/mcp/") || !strings.Contains(string(cj), "/icaro/mcp.token") || strings.Contains(string(cj), "mcp.sock") {
		t.Fatalf("%s", cj)
	}
	if _, err := os.Stat(MemorySocketPath(e.m.layout, s.ID)); !os.IsNotExist(err) {
		t.Fatalf("a microVM session must not get a socket: %v", err)
	}
	tok, err := os.ReadFile(e.m.mcpTokenFile(s.ID))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := e.m.Authorize(ctx, "claude", string(tok)); err != nil || id != s.ID {
		t.Fatalf("%s %v", id, err)
	}
	ident, err := e.m.MCPIdentity(ctx, s.ID)
	if err != nil || ident.SessionID != s.ID || ident.ProjectID == "" || ident.Agent != "claude" || ident.Branch == "" {
		t.Fatalf("%+v %v", ident, err)
	}
	if _, err := e.m.MCPIdentity(ctx, "nope"); err == nil {
		t.Fatal("unknown session")
	}
	// A session of a runc profile has a socket and no relay identity.
	e.cfg.Profiles["plain"] = e.cfg.Profiles["codex"]
	plain, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "plain", Profile: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.MCPIdentity(ctx, plain.ID); err == nil || !strings.Contains(err.Error(), "over the relay") {
		t.Fatal(err)
	}
}

func TestMicroVMNeedsTheRelay(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4, func(o *Options) {
		p := o.Config.Profiles["claude"]
		p.Runtime = "kata-qemu"
		o.Config.Profiles["claude"] = p
	})
	s, err := e.m.Create(context.Background(), CreateRequest{RepoPath: e.repo, Name: "vm"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != StatusError || !strings.Contains(s.Error, "runs in a microVM") {
		t.Fatalf("%+v", s)
	}
}
