//go:build unix

package safefile

import (
	"os"
	"syscall"
)

// openFlags open without blocking, as a FIFO with no writer would
// otherwise block in open(2) forever, and without ever acquiring a
// controlling terminal. A preview container keeps Docker's default
// capabilities, mknod included, so a device node can appear in a worktree:
// it is opened only to be refused. Reads of a regular file ignore
// O_NONBLOCK.
const openFlags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOCTTY
