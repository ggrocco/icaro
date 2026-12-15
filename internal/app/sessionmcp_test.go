package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/session"
	"icaro/internal/store"
)

// TestSessionKindTools pins the MCP tools each session kind is served
// (Phase 22, acceptance criterion 9). People manage a bot's record and
// profile over the API only (ADR 0051), and so its computer and vault
// grants (ADR 0053, ADR 0055); no tool here, nor on the host's /mcp,
// changes any of them. A bot is served the browser tools only when it has
// a computer (ADR 0054). A new tool changes a list below, and its review
// keeps it that way.
func TestSessionKindTools(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), func(c *config.Config) {
		c.Computers.Profiles = map[string]config.ComputerProfile{"web": {Egress: []string{"*"}}}
		p := c.Profiles["codex"]
		p.Computer = "web"
		c.Profiles["codex"] = p
	})
	memoryTools := []string{"memory_provenance", "memory_query", "memory_write"}
	botTools := []string{"interrupt", "list_bots", "send_message"}
	browserTools := []string{"browser_check", "browser_click", "browser_close", "browser_dialog", "browser_downloads", "browser_handoff", "browser_hover", "browser_navigate", "browser_open",
		"browser_press", "browser_screenshot", "browser_scroll", "browser_select", "browser_snapshot", "browser_steps", "browser_tabs", "browser_type",
		"browser_upload", "browser_wait"}
	readWorkflows := []string{"get_integration", "get_run", "get_workflow", "get_workflow_schema", "list_agent_profiles",
		"list_integrations", "list_secrets", "list_workflows", "validate_workflow"}
	// A coding session's browser tools leave out browser_handoff, which
	// ends a bot's delivery (ADR 0053, settled question 2).
	sessionBrowserTools := slices.DeleteFunc(slices.Clone(browserTools), func(n string) bool { return n == "browser_handoff" })
	vaultTools := []string{"vault_get", "vault_list"}
	want := map[string][]string{
		session.KindAgent:  sorted(memoryTools, vaultTools, sessionBrowserTools),
		session.KindStep:   sorted(memoryTools, vaultTools, sessionBrowserTools),
		session.KindAssist: sorted(memoryTools, readWorkflows, []string{"get_draft", "propose_workflow", "run_workflow"}),
		session.KindBot:    sorted(memoryTools, botTools, browserTools),
	}
	for kind, names := range want {
		srv, ok := a.SessionMCP[kind]
		if !ok {
			t.Errorf("%s sessions are served no MCP server", kind)
			continue
		}
		if got := srv.ToolNames(); !slices.Equal(got, names) {
			t.Errorf("%s session tools = %v, want %v", kind, got, names)
		}
	}
	if len(a.SessionMCP) != len(want) {
		// A run session (an image step's workspace) gets no MCP server.
		t.Errorf("served kinds = %v, want %v", mapKeys(a.SessionMCP), mapKeys(want))
	}
	host := sorted(memoryTools, readWorkflows, []string{"create_workflow", "run_workflow", "update_workflow"})
	if got := a.MCP.ToolNames(); !slices.Equal(got, host) {
		t.Errorf("host tools = %v, want %v", got, host)
	}

	// The servers recorded are the ones the attachers serve: an agent
	// session's memory server and a bot session's bot server list the
	// same tools over their handlers.
	agent, err := a.Memory.SessionHandler(session.Identity{SessionID: "s_agent", ProjectID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if got := listTools(t, agent); !slices.Equal(got, sorted(memoryTools, vaultTools)) {
		t.Errorf("agent handler tools = %v", got)
	}
	// A session whose profile names a computer profile is served the
	// browser tools; one whose profile does not, or a session of another
	// kind, is not.
	ctx := context.Background()
	proj, err := a.Store.UpsertProject(ctx, &store.Project{Name: "app", RootPath: "/src/app"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		kind, profile string
		served        []string
	}{
		{session.KindAgent, "codex", want[session.KindAgent]},
		{session.KindStep, "codex", want[session.KindStep]},
		{session.KindAgent, "claude", sorted(memoryTools, vaultTools)},
	} {
		row := &store.SessionRow{Kind: s.kind, ProjectID: proj.ID, Profile: s.profile, Branch: store.NewID(), WorktreePath: "/w/" + store.NewID(), Status: session.StatusRunning}
		if err := a.Store.CreateSession(ctx, row); err != nil {
			t.Fatal(err)
		}
		h, err := a.Memory.SessionHandler(session.Identity{SessionID: row.ID, ProjectID: proj.ID})
		if err != nil {
			t.Fatal(err)
		}
		if got := listTools(t, h); !slices.Equal(got, s.served) {
			t.Errorf("%s session of %s: tools = %v, want %v", s.kind, s.profile, got, s.served)
		}
	}
	for _, b := range []*store.BotRow{{Name: "plain", Profile: "claude"}, {Name: "browsing", Profile: "claude", Computer: "web"}} {
		if err := a.Store.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
		bot, err := a.BotTools.BotHandler(session.Identity{SessionID: "s_" + b.Name, BotID: b.ID})
		if err != nil {
			t.Fatal(err)
		}
		served := sorted(memoryTools, botTools)
		if b.Computer != "" {
			served = want[session.KindBot]
		}
		if got := listTools(t, bot); !slices.Equal(got, served) {
			t.Errorf("%s bot handler tools = %v, want %v", b.Name, got, served)
		}
	}
}

func sorted(lists ...[]string) []string {
	out := slices.Concat(lists...)
	slices.Sort(out)
	return out
}

func mapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// listTools asks an MCP handler for its tools over streamable HTTP.
func listTools(t *testing.T, h http.Handler) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("tools/list: %d %s: %v", rec.Code, rec.Body, err)
	}
	var out []string
	for _, tool := range resp.Result.Tools {
		out = append(out, tool.Name)
	}
	return out
}
