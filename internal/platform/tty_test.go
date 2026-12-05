package platform

import (
	"os"
	"runtime"
	"testing"
)

// /dev/null is a character device but not a terminal: a command run with
// stdin from /dev/null (cron, CI, scripts) is non-interactive.
func TestIsTerminalDevNull(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if IsTerminal(f) {
		t.Fatalf("%s reported as a terminal", os.DevNull)
	}
}

func TestIsTerminalNotATerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	t.Cleanup(func() { _ = w.Close() })
	if IsTerminal(r) || IsTerminal(w) {
		t.Fatal("pipe reported as a terminal")
	}
	file, err := os.CreateTemp(t.TempDir(), "f")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if IsTerminal(file) {
		t.Fatal("regular file reported as a terminal")
	}
	if IsTerminal(nil) {
		t.Fatal("nil file reported as a terminal")
	}
}

// The slave side of a pseudo-terminal is a terminal, so the check is not
// simply always false.
func TestIsTerminalPTY(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("pty check runs on Linux and macOS")
	}
	if pty := openPTY(t); !IsTerminal(pty) {
		t.Fatalf("pty %s not reported as a terminal", pty.Name())
	}
}
