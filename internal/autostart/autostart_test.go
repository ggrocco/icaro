package autostart

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRun struct {
	calls []string
	fail  map[string]bool
	out   map[string]string
}

func (f *fakeRun) run(_ context.Context, name string, args ...string) ([]byte, error) {
	c := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, c)
	for k := range f.fail {
		if strings.HasPrefix(c, k) {
			return []byte("nope"), errors.New("exit 1")
		}
	}
	for k, v := range f.out {
		if strings.HasPrefix(c, k) {
			return []byte(v), nil
		}
	}
	return nil, nil
}

func newManager(t *testing.T, goos string) (*Manager, *fakeRun) {
	f := &fakeRun{fail: map[string]bool{}, out: map[string]string{}}
	return &Manager{
		GOOS: goos, UserDir: t.TempDir(), UID: 501, Exe: "/opt/icaro dir/icaro", Args: []string{"--home", "/Users/a/.icaro"},
		Home: "/Users/a/.icaro", LogFile: "/Users/a/.icaro/logs/daemon.log", Run: f.run,
	}, f
}

func TestLaunchdPlist(t *testing.T) {
	m, f := newManager(t, "darwin")
	u, err := m.Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u.Path, "Library/LaunchAgents/dev.icaro.daemon.plist") {
		t.Fatal(u.Path)
	}
	body := string(u.Content)
	for _, want := range []string{"<string>/opt/icaro dir/icaro</string>", "<string>--home</string>", "<string>serve</string>", "<key>RunAtLoad</key>\n  <true/>", "<key>SuccessfulExit</key>", "daemon.log"} {
		if !strings.Contains(body, want) {
			t.Fatalf("plist missing %q:\n%s", want, body)
		}
	}
	// Well-formed XML.
	dec := xml.NewDecoder(strings.NewReader(body))
	dec.Strict = false
	for {
		if _, err := dec.Token(); err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("plist is not XML: %v", err)
			}
			break
		}
	}
	if got := strings.Join(f.calls, "\n"); !strings.Contains(got, "launchctl bootstrap gui/501 "+u.Path) {
		t.Fatalf("calls: %s", got)
	}
	f.out["launchctl print"] = "state = running"
	st, _ := m.Status(context.Background())
	if !st.Installed || !st.Active {
		t.Fatalf("%+v", st)
	}
	if err := m.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(u.Path); !os.IsNotExist(err) {
		t.Fatal("plist not removed")
	}
}

func TestSystemdUnit(t *testing.T) {
	m, f := newManager(t, "linux")
	m.Args = []string{"--config", `/tmp/50% "odd".yaml`}
	u, err := m.Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body := string(u.Content)
	for _, want := range []string{
		`ExecStart="/opt/icaro dir/icaro" --config "/tmp/50%% \"odd\".yaml" serve`,
		"Environment=ICARO_HOME=/Users/a/.icaro", "RestartPreventExitStatus=3", "WantedBy=default.target",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("unit missing %q:\n%s", want, body)
		}
	}
	if !strings.HasSuffix(u.Path, ".config/systemd/user/icaro.service") {
		t.Fatal(u.Path)
	}
	if got := strings.Join(f.calls, "\n"); !strings.Contains(got, "systemctl --user enable --now icaro.service") {
		t.Fatal(got)
	}
	f.out["systemctl --user is-active"] = "active\n"
	if st, _ := m.Status(context.Background()); !st.Active || !st.Installed {
		t.Fatalf("%+v", st)
	}
	if err := m.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Uninstall(context.Background()); err != nil {
		t.Fatal("uninstall must be idempotent")
	}
}

func TestErrors(t *testing.T) {
	m, f := newManager(t, "linux")
	f.fail["systemctl --user enable"] = true
	if _, err := m.Install(context.Background()); err == nil {
		t.Fatal("enable failure must surface")
	}
	m.Exe = "relative/icaro"
	if _, err := m.Unit(); err == nil {
		t.Fatal("relative exe accepted")
	}
	w, _ := newManager(t, "windows")
	if _, err := w.Unit(); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := w.Status(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	d, df := newManager(t, "darwin")
	df.fail["launchctl bootstrap"] = true
	if _, err := d.Install(context.Background()); err == nil {
		t.Fatal("bootstrap failure must surface")
	}
	if systemdQuote("plain") != "plain" || systemdQuote("") != `""` {
		t.Fatal("quote")
	}
}

func TestInstallFilesystemErrors(t *testing.T) {
	ctx := context.Background()

	// The unit directory cannot be created under a file.
	m, _ := newManager(t, "linux")
	m.UserDir = filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(m.UserDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(ctx); err == nil {
		t.Fatal("mkdir under a file must fail")
	}

	// The unit path is a directory, so it cannot be written, and a
	// non-empty directory there cannot be uninstalled either.
	m, _ = newManager(t, "linux")
	p, _ := m.Path()
	if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(ctx); err == nil {
		t.Fatal("writing over a directory must fail")
	}
	if err := m.Uninstall(ctx); err == nil {
		t.Fatal("removing a non-empty directory must fail")
	}

	m, f := newManager(t, "linux")
	f.fail["systemctl --user daemon-reload"] = true
	if _, err := m.Install(ctx); err == nil || !strings.Contains(err.Error(), "daemon-reload") {
		t.Fatalf("daemon-reload failure must surface: %v", err)
	}

	w, _ := newManager(t, "windows")
	if err := w.Uninstall(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestExecRunner(t *testing.T) {
	out, err := ExecRunner(context.Background(), "sh", "-c", "echo hi; echo err >&2")
	if err != nil || !strings.Contains(string(out), "hi") || !strings.Contains(string(out), "err") {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := ExecRunner(context.Background(), "sh", "-c", "exit 3"); err == nil {
		t.Fatal("non-zero exit must be an error")
	}
}

func TestRestart(t *testing.T) {
	ctx := context.Background()
	for goos, want := range map[string]string{
		"darwin": "launchctl kickstart -k gui/501/dev.icaro.daemon",
		"linux":  "systemctl --user restart icaro.service",
	} {
		m, f := newManager(t, goos)
		if err := m.Restart(ctx); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		if len(f.calls) != 1 || f.calls[0] != want {
			t.Fatalf("%s: calls %v", goos, f.calls)
		}
		f.fail[want] = true
		if err := m.Restart(ctx); err == nil || !strings.Contains(err.Error(), "nope") {
			t.Fatalf("%s: failure not reported: %v", goos, err)
		}
	}
	m, _ := newManager(t, "plan9")
	if err := m.Restart(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("plan9: %v", err)
	}
}

func TestStop(t *testing.T) {
	ctx := context.Background()
	for goos, want := range map[string]string{
		"darwin": "launchctl kill SIGTERM gui/501/dev.icaro.daemon",
		"linux":  "systemctl --user stop icaro.service",
	} {
		m, f := newManager(t, goos)
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		if len(f.calls) != 1 || f.calls[0] != want {
			t.Fatalf("%s: calls %v", goos, f.calls)
		}
		f.fail[want] = true
		if err := m.Stop(ctx); err == nil || !strings.Contains(err.Error(), "nope") {
			t.Fatalf("%s: failure not reported: %v", goos, err)
		}
	}
	m, _ := newManager(t, "plan9")
	if err := m.Stop(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("plan9: %v", err)
	}
}
