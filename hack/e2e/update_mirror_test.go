//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/desktop"
	"icaro/internal/update"
)

// releaseMirror is a release source as GoReleaser publishes one (ADR
// 0060): /latest names the newest tag, and each tag holds its archive,
// release.json, checksums.txt and the checksums' ed25519 signature. It
// records every request, and the release it serves can change under a
// running daemon.
type releaseMirror struct {
	url  string
	key  string // the PEM public key the daemon trusts
	priv ed25519.PrivateKey

	mu    sync.Mutex
	files map[string][]byte
	hits  []string
}

// Release flaws a mirror can publish.
const (
	flawNone      = ""
	flawSignature = "signature" // checksums.txt signed by another key
	flawChecksum  = "checksum"  // the archive differs from its checksum
)

func newReleaseMirror(t *testing.T) *releaseMirror {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := update.PublicKeyPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	m := &releaseMirror{key: key, priv: priv, files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.hits = append(m.hits, r.URL.Path)
		b, ok := m.files[r.URL.Path]
		m.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

// publish makes version, whose archive holds bin as the icaro binary,
// the newest release, with flaw (flawNone for a sound one).
func (m *releaseMirror) publish(t *testing.T, version string, bin []byte, flaw string) {
	t.Helper()
	archive := tarGz(t, "icaro", bin)
	name := update.ArchiveName(version, runtime.GOOS, runtime.GOARCH)
	manifest := []byte(`{"version": "` + version + `", "requires_manual": false}` + "\n")
	sum, msum := sha256.Sum256(archive), sha256.Sum256(manifest)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n" + hex.EncodeToString(msum[:]) + "  " + update.ManifestFile + "\n")
	sig := ed25519.Sign(m.priv, sums)
	switch flaw {
	case flawSignature:
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		sig = ed25519.Sign(other, sums)
	case flawChecksum:
		archive = append(bytes.Clone(archive), 0)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files["/latest"] = []byte(version + "\n")
	m.files["/"+version+"/"+name] = archive
	m.files["/"+version+"/"+update.ManifestFile] = manifest
	m.files["/"+version+"/checksums.txt"] = sums
	m.files["/"+version+"/checksums.txt.sig"] = sig
}

// requests returns the paths asked for so far.
func (m *releaseMirror) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.hits...)
}

// downloaded reports whether any release archive was asked for.
func (m *releaseMirror) downloaded() bool {
	for _, p := range m.requests() {
		if strings.HasSuffix(p, ".tar.gz") {
			return true
		}
	}
	return false
}

// configure points the harness daemon at the mirror, trusting its key,
// with extra lines (indented, e.g. "  auto: install") under update:.
func (m *releaseMirror) configure(t *testing.T, h *harness, extra ...string) {
	t.Helper()
	cfg := filepath.Join(h.home, "config", "icaro.yaml")
	conf, err := os.ReadFile(cfg) //nolint:gosec // the harness's own config
	if err != nil {
		t.Fatal(err)
	}
	block := fmt.Sprintf("update:\n  base_url: %s\n  public_key: |\n    %s\n",
		m.url, strings.ReplaceAll(strings.TrimSpace(m.key), "\n", "\n    "))
	for _, l := range extra {
		block += l + "\n"
	}
	writeFile(t, cfg, string(conf)+block)
}

// installAt copies the harness binary into dir and runs that copy from
// then on, so an update swaps it and not bin/icaro. It returns the copy.
func installAt(t *testing.T, h *harness, dir string) string {
	t.Helper()
	data, err := os.ReadFile(h.bin)
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(dir, "icaro")
	writeFile(t, installed, string(data))
	if err := os.Chmod(installed, 0o755); err != nil { //nolint:gosec // an executable
		t.Fatal(err)
	}
	h.bin = installed
	return installed
}

// runningRelease is the version installRelease stamps: the daemon offers
// releases only to a release build, never to a development build named
// by a git hash, which is what bin/icaro is when CI checks out a commit
// with no tag in reach.
const runningRelease = "v1.0.0"

var releaseBuild struct {
	once sync.Once
	bin  []byte
}

// installRelease installs this tree, stamped runningRelease, in dir and
// runs that copy from then on. It returns the copy.
func installRelease(t *testing.T, h *harness, dir string) string {
	t.Helper()
	releaseBuild.once.Do(func() { releaseBuild.bin = buildVersion(t, runningRelease) })
	if releaseBuild.bin == nil {
		t.Fatal("the " + runningRelease + " build failed in another test")
	}
	installed := filepath.Join(dir, "icaro")
	writeFile(t, installed, string(releaseBuild.bin))
	if err := os.Chmod(installed, 0o755); err != nil { //nolint:gosec // an executable
		t.Fatal(err)
	}
	h.bin = installed
	t.Cleanup(func() { dumpUpdateLogs(t, h) })
	return installed
}

// dumpUpdateLogs prints the handoff watcher's log and the end of the
// daemon's log when the test failed: neither reaches the CI log
// otherwise. It runs before the harness removes the state root.
func dumpUpdateLogs(t *testing.T, h *harness) {
	if !t.Failed() {
		return
	}
	for _, name := range []string{"update-watch.log", "daemon.log"} {
		b, err := os.ReadFile(filepath.Join(h.home, "logs", name)) //nolint:gosec // the harness's state root
		if err != nil {
			t.Logf("%s: %v", name, err)
			continue
		}
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		if len(lines) > 80 {
			lines = lines[len(lines)-80:]
		}
		t.Logf("--- %s (last %d lines)\n%s", name, len(lines), strings.Join(lines, "\n"))
	}
}

// sameFile fails the test unless the file at p holds want.
func sameFile(t *testing.T, p string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(p) //nolint:gosec // a test path
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s was replaced", p)
	}
}

// notThere fails the test if any of paths exists.
func notThere(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists (%v)", p, err)
		}
	}
}

// app is the daemon as the desktop app reaches it: its socket client.
func app(t *testing.T, h *harness) *desktop.Daemon {
	t.Helper()
	d, err := desktop.Open(desktop.Options{Home: h.home, Icaro: h.bin})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// updateStatus asks the daemon for its update state; an error while it
// restarts is expected, and returned.
func updateStatus(d *desktop.Daemon) (*apiclient.UpdateStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return d.Client.UpdateStatus(ctx)
}

// waitUpdate polls the update state until ok holds, for up to within.
func waitUpdate(t *testing.T, d *desktop.Daemon, what string, within time.Duration, ok func(*apiclient.UpdateStatus) bool) *apiclient.UpdateStatus {
	t.Helper()
	deadline := time.Now().Add(within)
	var last *apiclient.UpdateStatus
	var lastErr error
	for time.Now().Before(deadline) {
		st, err := updateStatus(d)
		if err == nil {
			if ok(st) {
				return st
			}
			last = st
		}
		lastErr = err
		time.Sleep(time.Second)
	}
	t.Fatalf("timed out after %s waiting for %s; last state %+v (err %v)", within, what, last, lastErr)
	return nil
}

// checkNow asks the daemon to check the release source now.
func checkNow(t *testing.T, d *desktop.Daemon) *apiclient.UpdateStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := d.Client.CheckUpdate(ctx)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	return st
}

// icaroErr runs the CLI and returns its output and error, for commands
// expected to fail.
func (h *harness) icaroErr(ctx context.Context, stdin string, args ...string) (string, error) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.bin, args...) //nolint:gosec // test binary
	cmd.Dir, cmd.Env = h.repo, h.env
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// initRepo commits a README to the harness repository, so sessions can
// be created in it.
func initRepo(t *testing.T, h *harness) {
	t.Helper()
	writeFile(t, filepath.Join(h.repo, "README.md"), "update e2e\n")
	git(t, h.repo, "init", "-q", "-b", "main")
	git(t, h.repo, "add", "-A")
	git(t, h.repo, "-c", "user.email=e2e@icaro", "-c", "user.name=e2e", "commit", "-qm", "init")
}
