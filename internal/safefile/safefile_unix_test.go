//go:build unix

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A FIFO with no writer blocks a plain open forever. It is opened
// non-blocking and refused, whether named directly or through an in-tree
// symlink.
func TestReadFileRefusesFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pipe", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	r := openRoot(t, dir)
	for _, name := range []string{"pipe", "link"} {
		var err error
		within(t, func() { _, err = ReadFile(r, name, 1<<20) })
		if !errors.Is(err, ErrNotRegular) || !strings.Contains(err.Error(), "not a regular file (a named pipe)") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
