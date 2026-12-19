package localcmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"icaro/internal/app"
	"icaro/internal/cli"
	"icaro/internal/paths"
	"icaro/internal/update"
)

// recordWatch makes host.watch record its config and return err.
func recordWatch(t *testing.T, err error) *update.WatchConfig {
	t.Helper()
	got := &update.WatchConfig{}
	withMachine(t, func(m *machine) {
		m.watch = func(_ context.Context, wc update.WatchConfig) error {
			*got = wc
			return err
		}
	})
	return got
}

func TestWatchHandoffCommand(t *testing.T) {
	home := daemonEnv(t)
	wc := recordWatch(t, nil)
	var started, stopped []string
	withMachine(t, func(m *machine) {
		m.startDaemon = func(_ context.Context, exe string, args []string) error {
			started = append(started, exe+" "+strings.Join(args, " "))
			return nil
		}
		m.stopDaemon = func(_ context.Context, l paths.Layout, _ time.Duration) error {
			stopped = append(stopped, l.Root)
			return nil
		}
		m.locked = func(p string) (bool, error) { return p == filepath.Join(home, "run", "icaro.lock"), nil }
	})
	mustCLI(t, "--home", home, "update", "--watch-handoff", "--from", "v1.0.0", "--to", "v1.1.0", "--exe", "/opt/icaro", "--snapshot", "/s.db")
	if wc.From != "v1.0.0" || wc.To != "v1.1.0" || wc.Exe != "/opt/icaro" || wc.Snapshot != "/s.db" ||
		wc.RunDir != filepath.Join(home, "run") || wc.DB != filepath.Join(home, "config", "icaro.db") {
		t.Fatalf("config: %+v", wc)
	}
	ctx := context.Background()
	if held, err := wc.Locked(); err != nil || !held {
		t.Fatalf("locked: %v %v", held, err)
	}
	if err := wc.Start(ctx); err != nil || len(started) != 1 || started[0] != "/opt/icaro --home "+home {
		t.Fatalf("start: %v %q", err, started)
	}
	if err := wc.Stop(ctx); err != nil || len(stopped) != 1 || stopped[0] != home {
		t.Fatalf("stop: %v %q", err, stopped)
	}
	// No daemon answers yet.
	if _, err := wc.Health(ctx); err == nil {
		t.Fatal("health without a daemon")
	}

	failCLI(t, "needs --from, --to and --exe", "update", "--watch-handoff", "--from", "v1")
	recordWatch(t, errors.New("update rolled back"))
	failCLI(t, "rolled back", "update", "--watch-handoff", "--from", "v1", "--to", "v2", "--exe", "/x")
}

func TestWatchHandoffHealthAsksTheDaemon(t *testing.T) {
	old := app.Version
	app.Version = "v1.1.0"
	t.Cleanup(func() { app.Version = old })
	startDaemon(t)
	cfg, err := loadConfig(&cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	wc := watchConfig(&cli.Options{}, cfg, handoff{to: "v1.1.0"}, nil, slog.New(slog.DiscardHandler))
	if v, err := wc.Health(context.Background()); err != nil || v != "v1.1.0" {
		t.Fatalf("%q %v", v, err)
	}
}

func TestWatchHandoffThroughTheLoginService(t *testing.T) {
	calls := serviceHost(t, nil)
	wc := recordWatch(t, nil)
	mustCLI(t, "update", "--watch-handoff", "--from", "v1", "--to", "v2", "--exe", "/opt/icaro/bin/icaro", "--service")
	ctx := context.Background()
	if err := wc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := wc.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(*calls, "\n")
	want := []string{"systemctl --user restart", "systemctl --user stop"}
	if runtime.GOOS == "darwin" {
		want = []string{"launchctl kickstart -k", "launchctl kill SIGTERM"}
	}
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Fatalf("calls %q lack %q", joined, w)
		}
	}
	withMachine(t, func(m *machine) {
		m.userHome = func() (string, error) { return "", errors.New("no home") }
	})
	failCLI(t, "no home", "update", "--watch-handoff", "--from", "v1", "--to", "v2", "--exe", "/x", "--service")
}

func TestHandOffManually(t *testing.T) {
	ctx := context.Background()
	daemonEnv(t)
	cfg, err := loadConfig(&cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// No daemon: nothing to hand off.
	if ran, err := handOffManually(ctx, &cli.Options{}, cfg, "/x", "v1", "v2", io.Discard); err != nil || ran {
		t.Fatalf("%v %v", ran, err)
	}

	startDaemon(t) // a new home: load its config
	if cfg, err = loadConfig(&cli.Options{}); err != nil {
		t.Fatal(err)
	}
	wc := recordWatch(t, nil)
	stopErr := errors.New("still running")
	withMachine(t, func(m *machine) {
		m.userHome = func() (string, error) { return t.TempDir(), nil } // no login service installed
		m.stopDaemon = func(context.Context, paths.Layout, time.Duration) error { return stopErr }
	})
	if ran, err := handOffManually(ctx, &cli.Options{}, cfg, "/x", "v1.0.0", "v1.1.0", io.Discard); !ran || !errors.Is(err, stopErr) {
		t.Fatalf("stop error: %v %v", ran, err)
	}
	stopErr = nil
	// The daemon under test keeps running: the snapshot reads its live
	// database, as VACUUM INTO allows.
	ran, err := handOffManually(ctx, &cli.Options{}, cfg, "/x", "v1.0.0", "v1.1.0", io.Discard)
	if err != nil || !ran {
		t.Fatalf("%v %v", ran, err)
	}
	if wc.From != "v1.0.0" || wc.To != "v1.1.0" || wc.Snapshot != filepath.Join(cfg.Layout().Backups(), "icaro-v1.0.0.db") {
		t.Fatalf("watch: %+v", wc)
	}
	if _, err := os.Stat(wc.Snapshot); err != nil {
		t.Fatal(err)
	}
	// A snapshot that cannot be written stops the handoff.
	if err := os.RemoveAll(cfg.Layout().Backups()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Layout().Backups(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := handOffManually(ctx, &cli.Options{}, cfg, "/x", "v1.0.0", "v1.1.0", io.Discard); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatal(err)
	}
}

func TestHandOffManuallyStopsTheLoginService(t *testing.T) {
	calls := serviceHost(t, nil)
	mustCLI(t, "service", "install")
	startDaemon(t)
	recordWatch(t, nil)
	cfg, err := loadConfig(&cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := handOffManually(context.Background(), &cli.Options{}, cfg, "/opt/icaro/bin/icaro", "v1", "v2", io.Discard); err != nil || !ran {
		t.Fatalf("%v %v", ran, err)
	}
	want := "systemctl --user stop"
	if runtime.GOOS == "darwin" {
		want = "launchctl kill SIGTERM"
	}
	if !strings.Contains(strings.Join(*calls, "\n"), want) {
		t.Fatalf("calls %q", *calls)
	}
}

func TestSnapshotStoppedSkipsPostgres(t *testing.T) {
	daemonEnv(t)
	cfg, err := loadConfig(&cli.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.Driver = "postgres"
	if p, err := snapshotStopped(context.Background(), cfg, "v1"); err != nil || p != "" {
		t.Fatalf("%q %v", p, err)
	}
}

// signedLocalRelease serves version as a signed release whose binary is
// a script printing the version, for the platform the tests run on.
func signedLocalRelease(t *testing.T, version string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	bin := []byte("#!/bin/sh\necho " + version + "\n")
	if err := tw.WriteHeader(&tar.Header{Name: "icaro", Mode: 0o755, Size: int64(len(bin)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(bin)
	_ = tw.Close()
	_ = zw.Close()
	name := update.ArchiveName(version, runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(buf.Bytes())
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n")
	files := map[string][]byte{
		"/latest":                  []byte(version + "\n"),
		"/" + version + "/" + name: buf.Bytes(),
		"/" + version + "/" + update.ChecksumsFile: sums,
		"/" + version + "/" + update.SignatureFile: ed25519.Sign(priv, sums),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL)
	t.Setenv("ICARO_UPDATE__PUBLIC_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
}

func TestUpdateYesHandsOffToTheNewDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no update on Windows")
	}
	startDaemon(t)
	signedLocalRelease(t, "v9.9.9")
	exe := fakeBinary(t)
	old := currentVersion
	currentVersion = func() string { return "v1.0.0" }
	t.Cleanup(func() { currentVersion = old })
	wc := recordWatch(t, nil)
	withMachine(t, func(m *machine) {
		m.userHome = func() (string, error) { return t.TempDir(), nil }
		m.stopDaemon = func(context.Context, paths.Layout, time.Duration) error { return nil }
	})
	wantCLI(t, []string{"update", "--yes"}, "installed v9.9.9", "daemon restarted on v9.9.9")
	if b, _ := os.ReadFile(exe); !strings.Contains(string(b), "v9.9.9") { //nolint:gosec // test file
		t.Fatalf("binary %q", b)
	}
	if wc.From != "v1.0.0" || wc.To != "v9.9.9" || wc.Exe != exe || wc.Snapshot == "" {
		t.Fatalf("watch: %+v", wc)
	}

	// The watcher rolled back: the command says so.
	writeFile(t, filepath.Dir(exe), "icaro", "new")
	recordWatch(t, errors.New("update rolled back from v9.9.9 to v1.0.0: no answer"))
	failCLI(t, "did not come back on it: update rolled back", "update", "--yes")
}
