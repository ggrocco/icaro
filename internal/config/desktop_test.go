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
	if !b.HasDesktop() || b.Image != DefaultBrowserImage || b.DesktopResolution() != DefaultDesktopResolution || b.DesktopShmBytes() != DefaultDesktopShmMB<<20 {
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
