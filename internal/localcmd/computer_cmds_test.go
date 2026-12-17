package localcmd

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// TestComputerCmds: the commands run the supervisor and the bridge with
// their flags; neither starts without what it needs.
func TestComputerCmds(t *testing.T) {
	cmd := newComputerHostCmd(nil)
	cmd.SetArgs([]string{"--resolution", "1280x800"})
	cmd.SetErr(io.Discard)
	cmd.SetOut(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "proxy is required") {
		t.Fatalf("no proxy: %v", err)
	}
	cmd = newComputerHostCmd(nil)
	cmd.SetArgs([]string{"--proxy", "p:3128", "--resolution", "huge"})
	cmd.SetErr(io.Discard)
	cmd.SetOut(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "resolution") {
		t.Fatalf("bad resolution: %v", err)
	}
	br := newComputerBridgeCmd(nil)
	br.SetArgs([]string{"--socket", filepath.Join(t.TempDir(), "none.sock")})
	br.SetIn(strings.NewReader(""))
	br.SetOut(io.Discard)
	br.SetErr(io.Discard)
	if err := br.Execute(); err == nil {
		t.Fatal("a bridge with no supervisor")
	}
}
