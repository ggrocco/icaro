//go:build !linux && !darwin

package platform

import (
	"os"
	"testing"
)

// openPTY skips: the pty check runs on Linux and macOS.
func openPTY(t *testing.T) *os.File {
	t.Helper()
	t.Skip("pty check runs on Linux and macOS")
	return nil
}
