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

// TestConfigureBrowser: every agent with MCP gets the browser server
// pointed at the session's Chrome; a plain shell gets nothing.
func TestConfigureBrowser(t *testing.T) {
	for name, file := range map[string]string{"claude": ".claude.json", "gemini": ".gemini/settings.json", "codex": ".codex/config.toml"} {
		f := &fakeFiles{}
		for i := 0; i < 2; i++ {
			if err := Agents[name].ConfigureBrowser(f); err != nil {
				t.Fatal(name, err)
			}
		}
		got := f.files[file]
		if !strings.Contains(got, "playwright-mcp") || !strings.Contains(got, BrowserCDP) {
			t.Fatalf("%s: %s", name, got)
		}
		if name == "codex" && strings.Count(got, "[mcp_servers.browser]") != 1 {
			t.Fatalf("codex: %s", got)
		}
	}
	sh := &fakeFiles{}
	if err := Agents[""].ConfigureBrowser(sh); err != nil || len(sh.files) != 0 {
		t.Fatal(err, sh.files)
	}
	if err := Agents["claude"].ConfigureBrowser(&fakeFiles{readErr: map[string]error{".claude.json": errIO}}); !errors.Is(err, errIO) {
		t.Fatal(err)
	}
	if !strings.Contains(BrowserPreamble, "vault_get") {
		t.Fatal("the preamble names the vault tools")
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
