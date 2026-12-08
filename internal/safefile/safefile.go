// Package safefile reads, on the host, files that an agent controls: a
// session's worktree, a run's /workspace, a profile home. Such a tree can
// hold anything the agent (or a preview stack mounting it) wrote, so
// every read here:
//
//   - opens the name through an os.Root, so neither a symlink nor ".."
//     leads out of the tree (symlinks inside it are followed);
//   - opens it non-blocking, so a FIFO cannot hang the reader;
//   - accepts only a regular file, so a directory, FIFO or device is
//     refused before a byte is read;
//   - in ReadFile and Copy, stops at the caller's limit whatever the
//     file's reported size, so a huge or still-growing file fails instead
//     of tying up the daemon. A caller of Open bounds its own reading.
//
// A missing name still satisfies errors.Is(err, fs.ErrNotExist), so
// callers can keep skipping optional files.
package safefile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// ErrNotRegular reports a name that is not a regular file.
var ErrNotRegular = errors.New("not a regular file")

// ErrTooLarge reports a file holding more bytes than the caller's limit.
var ErrTooLarge = errors.New("exceeds the size limit")

// ReadFileIn reads the regular file name below dir, at most limit bytes.
func ReadFileIn(dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return ReadFile(root, name, limit)
}

// ReadFile reads the regular file name below root, at most limit bytes.
func ReadFile(root *os.Root, name string, limit int64) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := Copy(&buf, root, name, limit); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Copy copies the regular file name below root to dst and returns the
// bytes copied. A file over limit bytes fails with ErrTooLarge, possibly
// after limit bytes reached dst, so on any error dst must be discarded.
func Copy(dst io.Writer, root *os.Root, name string, limit int64) (int64, error) {
	f, fi, err := Open(root, name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	tooLarge := &fs.PathError{Op: "read", Path: name, Err: fmt.Errorf("%w of %d bytes", ErrTooLarge, limit)}
	if fi.Size() > limit {
		return 0, tooLarge
	}
	n, err := io.Copy(dst, io.LimitReader(f, limit))
	if err != nil {
		return n, err
	}
	// The size is a hint only (proc files report zero, a file can grow
	// after the Stat): a byte past the limit is what makes it too large.
	if m, _ := f.Read(make([]byte, 1)); m > 0 {
		return n, tooLarge
	}
	return n, nil
}

// Open opens the regular file name below root for reading, for a caller
// that streams it, and returns it with its FileInfo. The caller closes it
// and bounds how much it reads.
func Open(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	f, err := root.OpenFile(name, openFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: name, Err: fmt.Errorf("%w (%s)", ErrNotRegular, kind(fi.Mode()))}
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// kind names a non-regular file type for an error message.
func kind(m fs.FileMode) string {
	switch {
	case m.IsDir():
		return "a directory"
	case m&fs.ModeNamedPipe != 0:
		return "a named pipe"
	case m&fs.ModeDevice != 0:
		return "a device"
	case m&fs.ModeSocket != 0:
		return "a socket"
	}
	return "a special file"
}
