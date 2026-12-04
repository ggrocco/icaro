//go:build linux || darwin

package cli

import (
	"os"
	"syscall"
	"testing"
)

// openSlave opens the terminal side of the pseudo-terminal named name.
func openSlave(t *testing.T, name string) *os.File {
	t.Helper()
	pts, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0) //nolint:gosec // the pty this test opened
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pts.Close() })
	return pts
}
