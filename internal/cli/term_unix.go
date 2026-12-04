//go:build linux || darwin

package cli

import (
	"os"
	"syscall"
	"unsafe"
)

// isTerminal asks the descriptor for its terminal attributes, as isatty(3)
// does; only a terminal answers.
func isTerminal(f *os.File) bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlReadTermios, uintptr(unsafe.Pointer(&t))) //nolint:gosec // isatty: the kernel fills t
	return errno == 0
}
