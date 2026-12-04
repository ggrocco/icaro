package cli

import (
	"os"
	"runtime"
	"testing"
)

// TestIsTerminalOnlyForTerminals: /dev/null is a character device but not
// a terminal, so a command run with `< /dev/null` reads its input instead
// of trying to turn off echo (`stty -echo` fails there).
func TestIsTerminalOnlyForTerminals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no /dev/null")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	if IsTerminal(null) {
		t.Error("/dev/null is reported as a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	if IsTerminal(r) {
		t.Error("a pipe is reported as a terminal")
	}
	f, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if IsTerminal(f) {
		t.Error("a regular file is reported as a terminal")
	}
	// The master side of a pseudo-terminal is a terminal.
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	defer func() { _ = ptm.Close() }()
	if !IsTerminal(ptm) {
		t.Error("a pseudo-terminal is not reported as a terminal")
	}
}
