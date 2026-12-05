//go:build linux

package creds

import (
	"io/fs"
	"syscall"
)

// isWhiteout reports whether fi is an overlayfs whiteout: the character
// device 0/0 the overlay leaves in the upper layer when the session deletes
// a file or directory that comes from the lower one, the seed.
func isWhiteout(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().Type() == fs.ModeDevice|fs.ModeCharDevice && st.Rdev == 0
}
