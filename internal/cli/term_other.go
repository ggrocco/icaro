//go:build !linux && !darwin && !windows

package cli

import "os"

// isTerminal falls back to "is a character device" where the release has
// no build: it also counts /dev/null.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
