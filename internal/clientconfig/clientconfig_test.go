package clientconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ICARO_HOME", home)
	t.Setenv("ICARO_CONFIG", "")
	for _, k := range []string{"ICARO_DAEMON__URL", "ICARO_DAEMON__TOKEN"} {
		t.Setenv(k, "") // restored after the test
		_ = os.Unsetenv(k)
	}
	return home
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDefaults(t *testing.T) {
	home := isolate(t)
	s, err := Load("")
	if err != nil || s.Version != CurrentVersion || s.Home != home || s.Remote() {
		t.Fatalf("%+v %v", s, err)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Layout().Root != home {
		t.Fatalf("layout %s", s.Layout().Root)
	}
	if ResolvedPath("") != "" {
		t.Fatal("no config file yet")
	}
}

// The client reads its keys from the file the daemon also reads, and
// ignores the daemon's.
func TestFileAndEnvironment(t *testing.T) {
	home := isolate(t)
	write(t, filepath.Join(home, "config", "icaro.yaml"), "version: 1\ndaemon:\n  url: http://127.0.0.1:1\n  listen: 127.0.0.1:2\nlimits:\n  cpus: 9\n")
	t.Setenv("ICARO_DAEMON__TOKEN", "12345")
	t.Setenv("ICARO_WORKFLOWS__CONCURRENCY", "many") // the daemon's, not ours
	s, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if s.Daemon.URL != "http://127.0.0.1:1" || s.Daemon.Token != "12345" || !s.Remote() {
		t.Fatalf("%+v", s.Daemon)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if ResolvedPath("") != filepath.Join(home, "config", "icaro.yaml") {
		t.Fatal(ResolvedPath(""))
	}
}

func TestValidate(t *testing.T) {
	s := &Settings{Version: 99, Daemon: Daemon{URL: "http://x"}}
	err := s.Validate()
	for _, want := range []string{"version 99", "home is required", "daemon.url is set but no token"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
	if CheckVersion(0) == nil || CheckVersion(CurrentVersion) != nil {
		t.Fatal("CheckVersion")
	}
}

func TestOpenHonoursTheFlags(t *testing.T) {
	isolate(t)
	flagHome := t.TempDir()
	write(t, filepath.Join(flagHome, "config", "icaro.yaml"), "daemon:\n  url: http://h:1\n  token: t\n")
	s, err := Open("", flagHome)
	if err != nil || s.Home != flagHome || s.Daemon.URL != "http://h:1" {
		t.Fatalf("--home: %+v %v", s, err)
	}
	if os.Getenv("ICARO_HOME") != flagHome {
		t.Fatal("--home is exported for the daemon")
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	write(t, p, "daemon:\n  url: http://h:2\n")
	if _, err := Open(p, ""); err == nil || !strings.Contains(err.Error(), "no token") {
		t.Fatalf("--config: %v", err)
	}
	if _, err := Open(p+".missing", ""); err == nil {
		t.Fatal("a missing --config file is an error")
	}
}

func TestConfigFileErrors(t *testing.T) {
	isolate(t)
	p := filepath.Join(t.TempDir(), "c.yaml")
	t.Setenv("ICARO_CONFIG", p+".missing")
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "ICARO_CONFIG") {
		t.Fatalf("missing ICARO_CONFIG: %v", err)
	}
	write(t, p, "daemon: [\n")
	t.Setenv("ICARO_CONFIG", p)
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("bad yaml names the file: %v", err)
	}
	write(t, p, "version: lots\n")
	if _, err := Load(""); err == nil {
		t.Fatal("a mistyped value is an error")
	}
	// A directory is found by Stat but cannot be read.
	if err := Decode(t.TempDir(), nil, &Settings{}); err == nil {
		t.Fatal("unreadable file")
	}
}

func TestDecodeLayersMaps(t *testing.T) {
	isolate(t)
	p := filepath.Join(t.TempDir(), "c.yaml")
	write(t, p, "a:\n  b: file\n  list: [1]\n")
	t.Setenv("ICARO_A__C", "env")
	var out struct {
		A struct {
			B, C, D string
			List    []int
		}
	}
	if err := Decode(p, map[string]any{"a.d": "default", "a.b": "default", "a.list": []int{7, 8}}, &out); err != nil {
		t.Fatal(err)
	}
	if out.A.B != "file" || out.A.C != "env" || out.A.D != "default" || len(out.A.List) != 1 {
		t.Fatalf("%+v", out)
	}
}

func TestEnvKeyAndExpandHome(t *testing.T) {
	if envKey("ICARO_MASTER_KEY") != "" || envKey("ICARO_CONFIG") != "" || envKey("ICARO_DAEMON__LISTEN") != "daemon.listen" {
		t.Fatal("envKey")
	}
	t.Setenv("HOME", "/home/u")
	if got := ExpandHome("~/x"); got != "/home/u/x" {
		t.Fatalf("expand: %s", got)
	}
	if got := ExpandHome("/abs"); got != "/abs" {
		t.Fatalf("abs: %s", got)
	}
}
