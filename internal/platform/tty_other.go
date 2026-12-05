//go:build !linux && !darwin && !windows

package platform

import "os"

// IsTerminal reports whether f is a character device. icaro ships for
// Linux, macOS and Windows, which make the real terminal check; this
// approximation only keeps other systems building.
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
