//go:build !windows

package doctor

import (
	"os"
	"syscall"
)

func osOwner(fi os.FileInfo, _ string) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
