package safefile

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// within fails the test when fn has not returned after a few seconds,
// instead of hanging the test binary on a blocked read.
func within(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked")
	}
}

func TestReadFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "a.txt", "hello")
	put(t, dir, "sub/b.txt", "nested")
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../a.txt", filepath.Join(dir, "sub", "up")); err != nil {
		t.Fatal(err)
	}
	r := openRoot(t, dir)
	for name, want := range map[string]string{"a.txt": "hello", "sub/b.txt": "nested", "link": "hello", "sub/up": "hello"} {
		got, err := ReadFile(r, filepath.FromSlash(name), 5+1)
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
	// The limit is inclusive.
	if got, err := ReadFile(r, "a.txt", 5); err != nil || string(got) != "hello" {
		t.Fatalf("a file of exactly the limit is read: %q %v", got, err)
	}
	if got, err := ReadFile(r, "a.txt", 4); !errors.Is(err, ErrTooLarge) || got != nil || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("a file over the limit fails and names itself: %q %v", got, err)
	}
	put(t, dir, "empty", "")
	if got, err := ReadFile(r, "empty", 0); err != nil || len(got) != 0 {
		t.Fatalf("an empty file reads as empty: %q %v", got, err)
	}
	if _, err := ReadFile(r, "missing", 10); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file is fs.ErrNotExist, so callers can skip it: %v", err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(r, "dangling", 10); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a dangling in-tree symlink is fs.ErrNotExist: %v", err)
	}
}

func TestReadFileRefusesEscapes(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	put(t, parent, "secret", "TOKEN=x")
	dir := filepath.Join(parent, "tree")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"abs":      filepath.Join(parent, "secret"),
		"rel":      "../secret",
		"dev-zero": "/dev/zero",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	r := openRoot(t, dir)
	for _, name := range []string{"abs", "rel", "dev-zero", "../secret", filepath.Join(parent, "secret")} {
		var got []byte
		var err error
		within(t, func() { got, err = ReadFile(r, name, 1<<20) })
		if err == nil || got != nil {
			t.Errorf("%s leads out of the tree and must be refused: %q", name, got)
		}
	}
}

func TestReadFileRefusesNonRegular(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := openRoot(t, dir)
	if _, err := ReadFile(r, "d", 10); !errors.Is(err, ErrNotRegular) || !strings.Contains(err.Error(), "open d: not a regular file (a directory)") {
		t.Fatalf("a directory: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	// A device: /dev itself as the tree, so no symlink is involved.
	var err error
	within(t, func() { _, err = ReadFileIn("/dev", "zero", 10) })
	if !errors.Is(err, ErrNotRegular) || !strings.Contains(err.Error(), "(a device)") {
		t.Fatalf("a device must be refused before it is read: %v", err)
	}
}

func TestReadFileIn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "x", "1")
	if got, err := ReadFileIn(dir, "x", 1); err != nil || string(got) != "1" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ReadFileIn(filepath.Join(dir, "missing"), "x", 1); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing tree: %v", err)
	}
}

// The size Stat reports is not trusted: proc files report zero, and a
// file may grow between the Stat and the read.
func TestCopyStopsAtTheLimitWhateverStatSays(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("no procfs")
	}
	r := openRoot(t, "/proc/self")
	fi, err := r.Stat("status")
	if err != nil || fi.Size() != 0 {
		t.Skipf("procfs reports a size here: %v %v", fi, err)
	}
	var buf bytes.Buffer
	n, err := Copy(&buf, r, "status", 8)
	if !errors.Is(err, ErrTooLarge) || n != 8 || buf.Len() != 8 {
		t.Fatalf("copied %d (%d buffered), %v; want the limit and ErrTooLarge", n, buf.Len(), err)
	}
}

func TestCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "f", "abc")
	r := openRoot(t, dir)
	var buf bytes.Buffer
	if n, err := Copy(&buf, r, "f", 3); err != nil || n != 3 || buf.String() != "abc" {
		t.Fatalf("%d %q %v", n, buf.String(), err)
	}
	if _, err := Copy(failWriter{}, r, "f", 3); !errors.Is(err, errWrite) {
		t.Fatalf("a failing writer: %v", err)
	}
	// A file over the limit fails before anything is copied.
	f, err := os.Create(filepath.Join(dir, "sparse"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	buf.Reset()
	if n, err := Copy(&buf, r, "sparse", 1<<20); !errors.Is(err, ErrTooLarge) || n != 0 || buf.Len() != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

var errWrite = errors.New("write failed")

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestKind(t *testing.T) {
	t.Parallel()
	for m, want := range map[fs.FileMode]string{
		fs.ModeDir:                        "a directory",
		fs.ModeNamedPipe:                  "a named pipe",
		fs.ModeDevice:                     "a device",
		fs.ModeDevice | fs.ModeCharDevice: "a device",
		fs.ModeSocket:                     "a socket",
		fs.ModeIrregular:                  "a special file",
	} {
		if got := kind(m); got != want {
			t.Errorf("%v: %q, want %q", m, got, want)
		}
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "f", "abc")
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := openRoot(t, dir)
	f, fi, err := Open(r, "f")
	if err != nil || fi.Size() != 3 {
		t.Fatalf("%v %v", fi, err)
	}
	b := make([]byte, 8)
	if n, _ := f.Read(b); string(b[:n]) != "abc" {
		t.Fatalf("%q", b[:n])
	}
	_ = f.Close()
	if f, fi, err := Open(r, "d"); !errors.Is(err, ErrNotRegular) || f != nil || fi != nil {
		t.Fatalf("a directory: %v %v %v", f, fi, err)
	}
	if _, _, err := Open(r, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: %v", err)
	}
}
