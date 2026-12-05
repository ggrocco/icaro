package localcmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"icaro/internal/cli"
)

// The commands that need the daemon's own machine are marked host-only, so
// the Windows client refuses them (ADR 0039); the offline tools are not.
func TestHostOnlyCommands(t *testing.T) {
	root := cli.Tree(Commands()...)
	find := func(path string) *cobra.Command {
		t.Helper()
		c, _, err := root.Find(strings.Fields(path))
		if err != nil || c.CommandPath() != "icaro "+path {
			t.Fatalf("no command %q (%v)", path, err)
		}
		return c
	}
	for _, p := range []string{
		"serve", "service status", "init", "setup", "migrate", "token list", "doctor", "update",
		"usage", "sh", "claude", "codex", "login", "session attach",
	} {
		if !cli.HostOnly(find(p)) {
			t.Errorf("icaro %s is not host-only", p)
		}
	}
	for _, p := range []string{
		"schema", "mcp", "egress-proxy", "skill", "integration validate", "integration schema",
		"integration add", "preview lint", "memory model", "session list", "version",
	} {
		if cli.HostOnly(find(p)) {
			t.Errorf("icaro %s is host-only", p)
		}
	}
}
