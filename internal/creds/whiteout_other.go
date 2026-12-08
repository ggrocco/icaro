//go:build !linux

package creds

import "io/fs"

// isWhiteout is always false here: overlay homes exist only on Linux.
func isWhiteout(fs.FileInfo) bool { return false }
