//go:build linux || darwin

package platform

import (
	"os"
	"syscall"
	"unsafe"
)

// IsTerminal reports whether f is a terminal: the terminal-attributes ioctl
// (TCGETS on Linux, TIOCGETA on macOS) succeeds on it. Being a character
// device is not enough: /dev/null is one too.
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlGetTermios,
		uintptr(unsafe.Pointer(&t))) //nolint:gosec // G103: a pointer to a local Termios, the documented ioctl argument
	return errno == 0
}
