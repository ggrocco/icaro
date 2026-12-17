package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopProfile(t *testing.T) {
	home := isolate(t)
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `version: 1
profiles:
  browser:
    agent: claude
    egress: [api.anthropic.com]
    desktop: {enabled: true}
  wide:
    agent: claude
    image: example/custom:1
    egress: []
    desktop: {enabled: true, resolution: 2560x1440, shm_mb: 4096}
`
	if err := os.WriteFile(filepath.Join(home, "config", "icaro.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := cfg.Profiles["browser"]
	if !b.HasDesktop() || b.Image != DefaultAgentImage || b.DesktopResolution() != DefaultDesktopResolution || b.DesktopShmBytes() != DefaultDesktopShmMB<<20 {
		t.Fatalf("%+v", b)
	}
	w := cfg.Profiles["wide"]
	if w.Image != "example/custom:1" || w.DesktopResolution() != "2560x1440" || w.DesktopShmBytes() != 4096<<20 {
		t.Fatalf("%+v", w)
	}
	c := cfg.Profiles["claude"]
	if c.HasDesktop() || c.Image != DefaultAgentImage || c.DesktopResolution() != DefaultDesktopResolution {
		t.Fatalf("%+v", c)
	}
	if g := cfg.Profiles["gemini"]; g.Agent != "gemini" || len(g.Egress) == 0 || g.HasDesktop() {
		t.Fatalf("%+v", g)
	}
}

func TestDesktopValidation(t *testing.T) {
	isolate(t)
	for _, tc := range []struct {
		d    DesktopConfig
		want string
	}{
		{DesktopConfig{Enabled: true, Resolution: "big"}, "resolution"},
		{DesktopConfig{Enabled: true, Resolution: "320x200"}, "resolution"},
		{DesktopConfig{Enabled: true, Resolution: "9000x9000"}, "resolution"},
		{DesktopConfig{Enabled: true, ShmMB: 1}, "shm_mb"},
		{DesktopConfig{Enabled: true, ShmMB: 1 << 20}, "shm_mb"},
	} {
		cfg, err := Load("")
		if err != nil {
			t.Fatal(err)
		}
		p := cfg.Profiles["shell"]
		d := tc.d
		p.Desktop = &d
		cfg.Profiles["shell"] = p
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v", tc.d, err)
		}
	}
}

// TestDesktopComputer: a desktop profile's sessions get a computer (ADR
// 0053, settled question 3): the one the profile names, or else one with
// the profile's own egress list and runtime at the desktop's screen.
func TestDesktopComputer(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Computers.Profiles = map[string]ComputerProfile{"web": {Egress: []string{"*"}, Limits: ComputerLimits{MemoryMB: 512}}}
	cfg.Limits.MemoryMB = 4096
	cfg.Profiles["desk"] = ProfileConfig{Agent: "claude", Egress: []string{"example.com"}, Runtime: "runc",
		Desktop: &DesktopConfig{Enabled: true, Resolution: "1280x800", ShmMB: 512}}
	cfg.Profiles["named"] = ProfileConfig{Agent: "claude", Egress: []string{}, Computer: "web", Desktop: &DesktopConfig{Enabled: true}}
	cfg.Profiles["off"] = ProfileConfig{Agent: "claude", Egress: []string{}, Desktop: &DesktopConfig{}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for profile, want := range map[string]string{"desk": "desktop:desk", "named": "web", "off": "", "shell": "", "nope": ""} {
		if got := cfg.SessionComputer(profile); got != want {
			t.Errorf("SessionComputer(%s) = %q, want %q", profile, got, want)
		}
	}
	p, ok := cfg.ComputerProfile("desktop:desk")
	if !ok || len(p.Egress) != 1 || p.Egress[0] != "example.com" || p.ScreenResolution() != "1280x800" || p.ShmBytes() != 512<<20 || p.Runtime != "runc" {
		t.Fatalf("%+v %v", p, ok)
	}
	// The egress list is the computer's own copy.
	p.Egress[0] = "changed.example"
	if cfg.Profiles["desk"].Egress[0] != "example.com" {
		t.Fatal("the computer profile shares the agent profile's egress list")
	}
	if p, ok := cfg.ComputerProfile("web"); !ok || p.Egress[0] != "*" {
		t.Fatalf("%+v %v", p, ok)
	}
	// Only a desktop profile that names no computer implies one.
	for _, name := range []string{"desktop:named", "desktop:off", "desktop:shell", "desktop:nope", "nope", "desk"} {
		if _, ok := cfg.ComputerProfile(name); ok {
			t.Errorf("ComputerProfile(%s) exists", name)
		}
	}
	if l := cfg.ComputerLimits("desktop:desk"); l.MemoryMB != 4096 {
		t.Fatalf("%+v", l)
	}
	if l := cfg.ComputerLimits("web"); l.MemoryMB != 512 {
		t.Fatalf("%+v", l)
	}
	// A profile that names its computer sets the screen there.
	cfg.Profiles["named"] = ProfileConfig{Agent: "claude", Egress: []string{}, Computer: "web", Desktop: &DesktopConfig{Enabled: true, ShmMB: 512}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "profiles.named.desktop: set resolution and shm_mb in computers.profiles.web") {
		t.Fatal(err)
	}
}

func TestIsRetiredBrowserImage(t *testing.T) {
	for image, want := range map[string]bool{
		RetiredBrowserImage:                                   true,
		"ghcr.io/ggrocco/icaro-agent-browser:v1.2.0":          true,
		"ghcr.io/ggrocco/icaro-agent-browser@sha256:0123abcd": true,
		"icaro-agent-browser":                                 true,
		" localhost:5000/icaro-agent-browser:dev ":            true,
		DefaultAgentImage:                                     false,
		"example.com/icaro-agent-browser-extra:1":             false,
		"example.com/icaro-agent-browser/other:1":             false,
		"":                     false,
		"localhost:5000/agent": false,
	} {
		if got := IsRetiredBrowserImage(image); got != want {
			t.Errorf("IsRetiredBrowserImage(%q) = %v", image, got)
		}
	}
}
