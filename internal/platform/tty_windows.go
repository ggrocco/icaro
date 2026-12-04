//go:build windows

package platform

import (
	"os"
	"syscall"
)

// IsTerminal reports whether f is a console: GetConsoleMode succeeds only
// on a console handle, not on NUL, a file or a pipe.
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(f.Fd()), &mode) == nil
}
