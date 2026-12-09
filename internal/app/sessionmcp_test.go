package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"icaro/internal/session"
)

// TestSessionKindTools pins the MCP tools each session kind is served
// (Phase 22, acceptance criterion 9). People manage a bot's record and
// profile over the API only (ADR 0051), and so its computer and vault
// grants when they come (ADR 0053, ADR 0055); no tool here, nor on the
// host's /mcp, changes any of them. A new tool changes a list below, and
// its review keeps it that way.
func TestSessionKindTools(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), nil)
	memoryTools := []string{"memory_provenance", "memory_query", "memory_write"}
	readWorkflows := []string{"get_integration", "get_run", "get_workflow", "get_workflow_schema", "list_agent_profiles",
		"list_integrations", "list_secrets", "list_workflows", "validate_workflow"}
	want := map[string][]string{
		session.KindAgent:  sorted(memoryTools, []string{"vault_get", "vault_list"}),
		session.KindStep:   sorted(memoryTools, []string{"vault_get", "vault_list"}),
		session.KindAssist: sorted(memoryTools, readWorkflows, []string{"get_draft", "propose_workflow", "run_workflow"}),
		session.KindBot:    sorted(memoryTools, []string{"interrupt", "list_bots", "send_message"}),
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
	if got := listTools(t, agent); !slices.Equal(got, want[session.KindAgent]) {
		t.Errorf("agent handler tools = %v", got)
	}
	bot, err := a.BotTools.BotHandler(session.Identity{SessionID: "s_bot", BotID: "b_1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := listTools(t, bot); !slices.Equal(got, want[session.KindBot]) {
		t.Errorf("bot handler tools = %v", got)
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
