package localcmd

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"icaro/internal/apiclient"
	"icaro/internal/assist/distill"
	"icaro/internal/container"
	"icaro/internal/update"
)

// fakeImages pins images in the real store without an engine.
type fakeImages struct {
	pins    container.PinStore
	digest  string
	pingErr error
	pinErr  error
	pulled  []bool
}

func (f *fakeImages) Ping(context.Context) error { return f.pingErr }

func (f *fakeImages) Pin(ctx context.Context, ref string, pull bool) (string, error) {
	if f.pinErr != nil {
		return "", f.pinErr
	}
	f.pulled = append(f.pulled, pull)
	return f.digest, f.pins.PinImage(ctx, ref, f.digest)
}

func (f *fakeImages) Close() error { return nil }

// withImages makes setup pin through f.
func withImages(t *testing.T, f *fakeImages) {
	t.Helper()
	withMachine(t, func(m *machine) {
		m.images = func(_ context.Context, _ string, pins container.PinStore) (imagePinner, error) {
			f.pins = pins
			return f, nil
		}
	})
}

func TestSetupPinsProfileImages(t *testing.T) {
	setupEnv(t)
	// A home that does not exist yet: setup asks to create it.
	t.Setenv("ICARO_HOME", filepath.Join(t.TempDir(), "new"))
	f := &fakeImages{digest: "sha256:one"}
	withImages(t, f)

	out := wantCLI(t, []string{"setup", "--yes"}, "images: pinned", "sha256:one", "next: `icaro login claude`")
	if len(f.pulled) == 0 || f.pulled[0] {
		t.Fatalf("first pin pulled %v:\n%s", f.pulled, out)
	}
	// Pinned images are left alone.
	wantCLI(t, []string{"setup"}, "everything is up to date")

	// Re-pinning asks; without consent setup reports it incomplete.
	failCLI(t, "setup incomplete", "setup", "--update-images")

	f.digest = "sha256:two"
	wantCLI(t, []string{"setup", "--yes", "--update-images"}, "-> sha256:two")
	if !f.pulled[len(f.pulled)-1] {
		t.Error("--update-images did not pull")
	}
	// The same digest again changes nothing.
	wantCLI(t, []string{"setup", "--yes", "--update-images"}, "everything is up to date")

	// A pull that fails is reported, and sessions retry on first use.
	f.pinErr = errors.New("pull refused")
	wantCLI(t, []string{"setup", "--yes", "--update-images"}, "pull refused (sessions will retry on first use)")

	f.pingErr = errors.New("engine down")
	wantCLI(t, []string{"setup", "--yes"}, "docker is not reachable (engine down)")

	withMachine(t, func(m *machine) {
		m.images = func(context.Context, string, container.PinStore) (imagePinner, error) {
			return nil, errors.New("bad docker host")
		}
	})
	failCLI(t, "bad docker host", "setup", "--yes")
}

func TestSetupWithoutDocker(t *testing.T) {
	home := setupEnv(t)
	t.Setenv("ICARO_DOCKER__HOST", "unix://"+filepath.Join(home, "no-docker.sock"))
	wantCLI(t, []string{"setup", "--yes"}, "images: docker is not reachable")
}

func TestSetupDeclinesToCreateTheHome(t *testing.T) {
	setupEnv(t)
	root := filepath.Join(t.TempDir(), "new")
	t.Setenv("ICARO_HOME", root)
	out := mustCLI(t, "setup", "--skip-images")
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("setup created %s without consent:\n%s", root, out)
	}
}

func TestSetupOverwriteKeepsABackup(t *testing.T) {
	home := setupEnv(t)
	cfgPath := filepath.Join(home, "config", "icaro.yaml")
	edited := "version: 1\nprofiles:\n  claude:\n    egress: [api.anthropic.com]\n"
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Dir(cfgPath), "icaro.yaml", edited)
	mustCLI(t, "setup", "--yes", "--skip-images")
	if b, _ := os.ReadFile(cfgPath + ".bak"); string(b) != edited { //nolint:gosec // test file
		t.Fatalf("backup = %q", b)
	}

	writeFile(t, filepath.Dir(cfgPath), "icaro.yaml", "profiles: [not, a, map\n")
	failCLI(t, "icaro.yaml", "setup", "--yes", "--skip-images")
}

func TestDockerImagesOpensTheEngine(t *testing.T) {
	ctx := context.Background()
	if _, err := dockerImages(ctx, "::not a host", nil); err == nil {
		t.Error("an invalid docker host opened")
	}
	p, err := dockerImages(ctx, "unix://"+filepath.Join(t.TempDir(), "none.sock"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if err := p.Ping(ctx); err == nil {
		t.Error("ping reached a socket that does not exist")
	}
	if _, err := p.Pin(ctx, "busybox:latest", false); err == nil {
		t.Error("pin reached a socket that does not exist")
	}
}

// secrets returns a readSecret that answers in order, then fails.
func secretsInOrder(answers ...string) func(string, io.Writer) (string, error) {
	return func(string, io.Writer) (string, error) {
		if len(answers) == 0 {
			return "", errors.New("terminal closed")
		}
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
}

func TestPasswordPromptOnATerminal(t *testing.T) {
	cases := []struct {
		name     string
		creating bool
		answers  []string
		want     string
		err      string
	}{
		{"unlock asks once", false, []string{"pw"}, "pw", ""},
		{"create asks twice", true, []string{"pw", "pw"}, "pw", ""},
		{"empty skips the repeat", true, []string{""}, "", ""},
		{"mismatch", true, []string{"pw", "other"}, "", "passwords do not match"},
		{"repeat fails", true, []string{"pw"}, "", "terminal closed"},
		{"read fails", false, nil, "", "terminal closed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withMachine(t, func(m *machine) {
				m.isTerminal = func(*os.File) bool { return true }
				m.readSecret = secretsInOrder(c.answers...)
			})
			var stderr strings.Builder
			got, err := passwordPrompt(&stderr, c.creating)()
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %q, %v", got, err)
			}
			if !strings.Contains(stderr.String(), "password-protected file") {
				t.Errorf("no explanation: %q", stderr.String())
			}
		})
	}
}

// serviceHost fakes the service manager: units go under a temp home and
// every launchctl/systemctl call is recorded and answered with err.
func serviceHost(t *testing.T, err error) *[]string {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no login service on " + runtime.GOOS)
	}
	daemonEnv(t)
	home := t.TempDir()
	var calls []string
	withMachine(t, func(m *machine) {
		m.userHome = func() (string, error) { return home, nil }
		m.executable = func() (string, error) { return "/opt/icaro/bin/icaro", nil }
		m.services = func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			if err != nil {
				return []byte("manager says no"), err
			}
			if name == "launchctl" {
				return []byte("state = running"), nil
			}
			return []byte("active"), nil
		}
	})
	return &calls
}

func TestServiceInstallStatusUninstall(t *testing.T) {
	calls := serviceHost(t, nil)
	wantCLI(t, []string{"service", "install"}, "installed ", "starts at login")
	wantCLI(t, []string{"service", "status"}, "installed: true", "active: true")
	wantCLI(t, []string{"service", "uninstall", "--yes"}, "login service removed")
	wantCLI(t, []string{"service", "status"}, "installed: false")
	if len(*calls) == 0 {
		t.Fatal("the service manager was never run")
	}
}

func TestServiceInstallReportsTheManagersError(t *testing.T) {
	serviceHost(t, errors.New("exit status 1"))
	failCLI(t, "manager says no", "service", "install")
}

func TestServiceNeedsTheBinaryAndHome(t *testing.T) {
	serviceHost(t, nil)
	withMachine(t, func(m *machine) {
		m.executable = func() (string, error) { return "icaro", nil }
	})
	failCLI(t, "must be absolute", "service", "install", "--dry-run")
	failCLI(t, "must be absolute", "service", "install")

	withMachine(t, func(m *machine) {
		m.executable = func() (string, error) { return "", errors.New("no executable") }
	})
	for _, args := range [][]string{{"service", "status"}, {"service", "uninstall", "--yes"}, {"service", "install"}, {"update", "--check"}} {
		failCLI(t, "no executable", args...)
	}

	withMachine(t, func(m *machine) {
		m.executable = func() (string, error) { return "/opt/icaro/bin/icaro", nil }
		m.userHome = func() (string, error) { return "", errors.New("no home") }
	})
	failCLI(t, "no home", "service", "status")
	failCLI(t, "no home", "skill", "install")
}

// fakeBinary makes host.executable a temp file with a kept previous
// version, so rollback can run without touching the test binary.
func fakeBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	exe := writeFile(t, dir, "icaro", "new")
	writeFile(t, dir, "icaro.prev", "old")
	withMachine(t, func(m *machine) {
		m.executable = func() (string, error) { return exe, nil }
	})
	return exe
}

func TestUpdateRollbackRestoresThePreviousBinary(t *testing.T) {
	daemonEnv(t)
	exe := fakeBinary(t)
	wantCLI(t, []string{"update", "--rollback", "--yes", "--no-restart"}, "restored "+exe)
	if b, _ := os.ReadFile(exe); string(b) != "old" { //nolint:gosec // test file
		t.Fatalf("binary = %q", b)
	}
	failCLI(t, "nothing to roll back to", "update", "--rollback", "--yes")

	// With no daemon running there is nothing to restart.
	writeFile(t, filepath.Dir(exe), "icaro.prev", "older")
	out := wantCLI(t, []string{"update", "--rollback", "--yes"}, "restored ")
	if strings.Contains(out, "daemon restarted") {
		t.Errorf("restarted a daemon that was not running:\n%s", out)
	}
}

func TestUpdateApplyRefusesAnUnverifiedRelease(t *testing.T) {
	daemonEnv(t)
	exe := fakeBinary(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			_, _ = w.Write([]byte("v9.9.9\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL)
	t.Setenv("ICARO_UPDATE__PUBLIC_KEY", "")
	old := currentVersion
	currentVersion = func() string { return "v1.0.0" }
	t.Cleanup(func() { currentVersion = old })

	failCLI(t, "", "update", "--yes")
	if b, _ := os.ReadFile(exe); string(b) != "new" { //nolint:gosec // test file
		t.Fatalf("binary changed to %q", b)
	}
	if _, err := os.Stat(update.PrevPath(exe)); err != nil {
		t.Fatalf("previous binary lost: %v", err)
	}
}

func TestSkillInstallErrors(t *testing.T) {
	home := t.TempDir()
	failCLI(t, "--target must be claude or codex", "skill", "install", "--target", "vim", "--home-dir", home)
	failCLI(t, `unknown skill "nope"`, "skill", "install", "nope", "--home-dir", home)
	failCLI(t, "", "skill", "install", "../x", "--home-dir", home)

	withMachine(t, func(m *machine) {
		m.self = func() (string, error) { return "", errors.New("no self") }
	})
	failCLI(t, "no self", "skill", "install", "--home-dir", home)

	// A config that is not JSON is left for the user to fix.
	writeFile(t, home, ".claude.json", "{not json")
	withMachine(t, func(m *machine) {
		m.self = func() (string, error) { return "/opt/icaro", nil }
	})
	failCLI(t, "is not valid JSON", "skill", "install", "--home-dir", home)

	// Codex's config path is a directory: reading it fails.
	codexHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(codexHome, ".codex", "config.toml"), 0o700); err != nil {
		t.Fatal(err)
	}
	failCLI(t, "", "skill", "install", "--target", "codex", "--home-dir", codexHome)
	// The skill directory is a file: copying fails.
	fileHome := t.TempDir()
	writeFile(t, fileHome, ".claude", "a file")
	failCLI(t, "", "skill", "install", "--home-dir", fileHome)
	// Claude's config is a directory: reading it fails.
	dirHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dirHome, ".claude.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	failCLI(t, "", "skill", "install", "--home-dir", dirHome)
}

// TestCommandsReportABrokenConfig: every local command that loads the
// daemon settings stops on a config that does not parse.
func TestCommandsReportABrokenConfig(t *testing.T) {
	setupEnv(t)
	t.Setenv("ICARO_CONFIG", writeFile(t, t.TempDir(), "bad.yaml", "version: [\n"))
	for _, args := range [][]string{
		{"setup", "--yes"}, {"init"}, {"migrate"}, {"token", "list"}, {"token", "create", "--name", "x"},
		{"token", "revoke", "x", "--yes"}, {"update", "--check"}, {"service", "status"},
		{"memory", "model", "list"}, {"memory", "model", "pull"}, {"memory", "model", "rm", "x"}, {"login", "claude"},
	} {
		failCLI(t, "bad.yaml", args...)
	}
}

func TestSkillInstallDefaultsAndList(t *testing.T) {
	home := t.TempDir()
	withMachine(t, func(m *machine) {
		m.userHome = func() (string, error) { return home, nil }
		m.self = func() (string, error) { return "/opt/icaro", nil }
	})
	wantCLI(t, []string{"skill", "list"}, "icaro-workflows")
	out := wantCLI(t, []string{"skill", "install", "--no-mcp"}, filepath.Join(home, ".claude", "skills", "icaro-workflows"))
	if strings.Contains(out, "mcp server") {
		t.Errorf("--no-mcp wrote the MCP entry:\n%s", out)
	}
	// A config without an mcpServers section gains one.
	writeFile(t, home, ".claude.json", `{"theme":"dark"}`)
	wantCLI(t, []string{"skill", "install"}, `mcp server "icaro" (/opt/icaro mcp)`)
	if b, _ := os.ReadFile(filepath.Join(home, ".claude.json")); !strings.Contains(string(b), `"theme": "dark"`) || !strings.Contains(string(b), `"/opt/icaro"`) { //nolint:gosec // test file
		t.Errorf(".claude.json = %s", b)
	}
}

func TestExecCommandsNeedAToken(t *testing.T) {
	daemonEnv(t)
	t.Setenv("ICARO_DAEMON__URL", "http://127.0.0.1:1")
	t.Setenv("ICARO_DAEMON__TOKEN", "")
	for _, args := range [][]string{{"sh"}, {"claude"}, {"session", "attach", "s1"}, {"login", "claude"}} {
		failCLI(t, "no token", args...)
	}
}

func TestExecInSessionLoadsTheDaemonSettings(t *testing.T) {
	fakeDaemon(t, map[string]any{"GET /api/v1/sessions/s1/exec": sessionExec})
	ran := recordRuns(t, nil)
	t.Setenv("ICARO_DAEMON__UI_LISTEN", "0.0.0.0:8787")
	failCLI(t, "must be a loopback address", "sh", "s1")
	if len(*ran) != 0 {
		t.Errorf("ran %v", *ran)
	}
}

func TestLoginNeedsTheRunDir(t *testing.T) {
	fakeDaemon(t, map[string]any{
		"POST /api/v1/profiles/claude/login":   apiclient.LoginInfo{Profile: "claude"},
		"DELETE /api/v1/profiles/claude/login": map[string]any{},
	})
	recordRuns(t, nil)
	failCLI(t, "seccomp.json", "login", "claude")
}

func TestUpdateApplyFetchesTheSignedChecksums(t *testing.T) {
	daemonEnv(t)
	exe := fakeBinary(t)
	var fetched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched = append(fetched, r.URL.Path)
		if r.URL.Path == "/latest" {
			_, _ = w.Write([]byte("v9.9.9\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_UPDATE__BASE_URL", srv.URL)
	t.Setenv("ICARO_UPDATE__PUBLIC_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	old := currentVersion
	currentVersion = func() string { return "v1.0.0" }
	t.Cleanup(func() { currentVersion = old })

	failCLI(t, "", "update", "--yes")
	if len(fetched) < 2 {
		t.Errorf("the release was never fetched: %v", fetched)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" { //nolint:gosec // test file
		t.Fatalf("binary changed to %q", b)
	}
}

func TestHomeFlagPicksTheConfig(t *testing.T) {
	setupEnv(t)
	home := t.TempDir()
	wantCLI(t, []string{"config", "show", "--home", home}, "version: 1")
	failCLI(t, "loopback", "config", "show", "--home", home, "--config", writeFile(t, home, "c.yaml", "daemon:\n  ui_listen: 0.0.0.0:1\n"))
}

func TestSetupReadsAnEmptyYAMLDocument(t *testing.T) {
	out, changed, err := DesiredConfig([]byte("~\n"))
	if err != nil || !changed || !strings.Contains(string(out), "profiles:") {
		t.Fatalf("%v %v %s", err, changed, out)
	}
}

// TestCommandsReportABrokenHome: a state directory that cannot be made,
// or a database that cannot be opened, stops every command that needs it.
func TestCommandsReportABrokenHome(t *testing.T) {
	home := setupEnv(t)
	writeFile(t, home, "run", "a file where the run dir goes")
	for _, args := range [][]string{
		{"init"}, {"migrate"}, {"token", "list"}, {"token", "create", "--name", "x"},
		{"token", "revoke", "x", "--yes"}, {"setup", "--yes"}, {"doctor"},
		{"integration", "add", "x"}, {"preview", "lint", t.TempDir()},
	} {
		failCLI(t, "", args...)
	}

	home = setupEnv(t)
	mustCLI(t, "setup", "--yes", "--skip-images")
	db := filepath.Join(home, "config", "icaro.db")
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(db, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"setup", "--yes", "--skip-images"}, {"init"}, {"token", "list"}} {
		failCLI(t, "unable to open database file", args...)
	}
}

func TestSetupStopsWhenTheBackupCannotBeWritten(t *testing.T) {
	home := setupEnv(t)
	dir := filepath.Join(home, "config")
	if err := os.MkdirAll(filepath.Join(dir, "icaro.yaml.bak"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "icaro.yaml", "version: 1\n")
	failCLI(t, "icaro.yaml.bak", "setup", "--yes", "--skip-images")
}

func TestToWireReportsShapesThatDoNotConvert(t *testing.T) {
	if _, err := toWire[apiclient.Session](func() {}); err == nil {
		t.Error("a func marshalled")
	}
	if _, err := toWire[apiclient.Session]([]int{1}); err == nil {
		t.Error("a list became a session")
	}
}

func TestSkillInstallStopsOnAFileItCannotWrite(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude", "skills", "icaro-workflows", "SKILL.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	failCLI(t, "SKILL.md", "skill", "install", "--no-mcp", "--home-dir", home)
}

func TestMemoryModelListMarksPulledModels(t *testing.T) {
	home := setupEnv(t)
	m := distill.Catalog[0]
	p := distill.Store{Dir: filepath.Join(home, "models")}.Path(m)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	// Sparse: a pulled model is recognised by its size.
	if err := f.Truncate(m.Size); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	out := mustCLI(t, "memory", "model", "list")
	if !strings.Contains(out, "yes") {
		t.Fatalf("pulled model not marked:\n%s", out)
	}
}

func TestServeAllowRemoteStillValidatesFlags(t *testing.T) {
	daemonEnv(t)
	failCLI(t, `invalid --log-level "loud"`, "serve", "--allow-remote", "--log-level", "loud")
}

func TestIntegrationValidateRejectsBrokenYAML(t *testing.T) {
	failCLI(t, "", "integration", "validate", writeFile(t, t.TempDir(), "m.yaml", "name: [\n"))
}
