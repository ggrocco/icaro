package creds

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestGeminiConfiguration: Gemini CLI gets the icaro server in
// ~/.gemini/settings.json, keeping the user's settings and servers, and
// the preamble in GEMINI.md.
func TestGeminiConfiguration(t *testing.T) {
	g, err := LookupAgent("gemini")
	if err != nil {
		t.Fatal(err)
	}
	if g.CanChat() || g.CanStep() || g.Run[0] != "gemini" || g.Login[len(g.Login)-1] != "gemini" || g.Login[1] != "NO_BROWSER=true" {
		t.Fatalf("%+v", g)
	}
	f := &fakeFiles{files: map[string]string{".gemini/settings.json": `{"theme":"x","mcpServers":{"mine":{"command":"m"}}}`}}
	for i := 0; i < 2; i++ {
		if err := g.Configure(f, true, "Hand off."); err != nil {
			t.Fatal(err)
		}
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(f.files[".gemini/settings.json"]), &cfg); err != nil {
		t.Fatal(err)
	}
	servers := cfg["mcpServers"].(map[string]any)
	icaro := servers["icaro"].(map[string]any)
	if cfg["theme"] != "x" || servers["mine"] == nil || icaro["command"] != "icaro" || icaro["type"] != nil {
		t.Fatalf("%s", f.files[".gemini/settings.json"])
	}
	if md := f.files[".gemini/GEMINI.md"]; strings.Count(md, preambleStart) != 1 || !strings.Contains(md, "Hand off.") {
		t.Fatalf("%q", md)
	}
	bad := &fakeFiles{files: map[string]string{".gemini/settings.json": "{"}}
	if err := g.Configure(bad, true, ""); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Fatal(err)
	}
}

// TestDropLegacyBrowser: the browser MCP server a desktop session's layer
// got while its browser ran in the agent's container (ADR 0050) goes, for
// every agent with MCP, and the session's other servers stay. A server
// the user changed stays too, and a layer without one is not written.
func TestDropLegacyBrowser(t *testing.T) {
	for name, file := range map[string]string{"claude": ".claude.json", "gemini": ".gemini/settings.json", "codex": ".codex/config.toml"} {
		a := Agents[name]
		f := &fakeFiles{}
		for _, srv := range []struct {
			name string
			cmd  []string
		}{{"mine", []string{"mine-mcp"}}, {"browser", legacyBrowserMCPCommand}, {"icaro", MCPCommand}} {
			if err := a.addMCP(f, srv.name, srv.cmd); err != nil {
				t.Fatal(name, err)
			}
		}
		if !strings.Contains(f.files[file], "playwright-mcp") {
			t.Fatalf("%s: %s", name, f.files[file])
		}
		if err := a.DropLegacyBrowser(f); err != nil {
			t.Fatal(name, err)
		}
		got := f.files[file]
		if strings.Contains(got, "playwright-mcp") || strings.Contains(got, "browser") || !strings.Contains(got, "mine-mcp") || !strings.Contains(got, `"icaro"`) && !strings.Contains(got, "[mcp_servers.icaro]") {
			t.Fatalf("%s: %s", name, got)
		}
		// Nothing to drop: nothing is written.
		ro := &fakeFiles{files: map[string]string{file: got}, writeErr: map[string]error{file: errIO}}
		if err := a.DropLegacyBrowser(ro); err != nil {
			t.Fatal(name, err)
		}
		if err := a.DropLegacyBrowser(&fakeFiles{writeErr: map[string]error{file: errIO}}); err != nil {
			t.Fatal(name, "a missing file:", err)
		}
		if err := a.DropLegacyBrowser(&fakeFiles{readErr: map[string]error{file: errIO}}); !errors.Is(err, errIO) {
			t.Fatal(name, err)
		}
	}
	// A browser server the user pointed elsewhere is theirs.
	edited := &fakeFiles{}
	if err := addMCPClaude(edited, "browser", []string{"my-browser"}); err != nil {
		t.Fatal(err)
	}
	if err := addMCPCodex(edited, "browser", []string{"playwright-mcp", "--headless"}); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{".claude.json": edited.files[".claude.json"], ".codex/config.toml": edited.files[".codex/config.toml"]}
	for _, name := range []string{"claude", "codex"} {
		if err := Agents[name].DropLegacyBrowser(edited); err != nil {
			t.Fatal(name, err)
		}
	}
	for file, want := range before {
		if edited.files[file] != want {
			t.Fatalf("%s changed: %s", file, edited.files[file])
		}
	}
	// A corrupt settings file is reported, not overwritten; a failing
	// write is returned.
	bad := &fakeFiles{files: map[string]string{".gemini/settings.json": "{"}}
	if err := Agents["gemini"].DropLegacyBrowser(bad); err == nil || !strings.Contains(err.Error(), "settings.json") || bad.files[".gemini/settings.json"] != "{" {
		t.Fatal(err)
	}
	stale := &fakeFiles{}
	if err := addMCPClaude(stale, "browser", legacyBrowserMCPCommand); err != nil {
		t.Fatal(err)
	}
	stale.writeErr = map[string]error{".claude.json": errIO}
	if err := Agents["claude"].DropLegacyBrowser(stale); !errors.Is(err, errIO) {
		t.Fatal(err)
	}
	if err := Agents[""].DropLegacyBrowser(&fakeFiles{readErr: map[string]error{".claude.json": errIO}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ComputerPreamble, "vault_get") || !strings.Contains(ComputerPreamble, "browser_tabs") {
		t.Fatal("the preamble names the browser and vault tools")
	}
}

func TestConfigureRelay(t *testing.T) {
	h := &fakeFiles{}
	cmd := RelayMCPCommand("http://icaro-egress:3129")
	if strings.Join(cmd, " ") != "icaro mcp --url http://icaro-egress:3129/mcp/ --token-file /icaro/mcp.token" {
		t.Fatal(cmd)
	}
	if err := Agents["claude"].ConfigureCommand(h, cmd, "p"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.files[".claude.json"], "--token-file") || strings.Contains(h.files[".claude.json"], "--socket") {
		t.Fatal(h.files[".claude.json"])
	}
}
