//go:build !linux && !darwin

package cli

import (
	"os"
	"testing"
)

func openPTY(t *testing.T) *os.File {
	t.Skip("pseudo-terminals are opened only on Linux and macOS")
	return nil
}
