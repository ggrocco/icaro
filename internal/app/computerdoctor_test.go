package app

import (
	"context"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/doctor"
)

// TestDesktopImageCheck: a profile that still names the agent-browser
// image is warned about, by name, with the way out.
func TestDesktopImageCheck(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Profiles: map[string]config.ProfileConfig{
		"claude": {Image: config.DefaultAgentImage},
		"web":    {Image: "ghcr.io/ggrocco/icaro-agent-browser:v1.4.0", Desktop: &config.DesktopConfig{Enabled: true}},
		"old":    {Image: config.RetiredBrowserImage},
	}}
	checks := ComputerChecks(ctx, cfg, nil, nil)
	if len(checks) != 1 || checks[0].Name != "desktop images" {
		t.Fatalf("%+v", checks)
	}
	res := checks[0].Run(ctx)
	if res.Severity != doctor.Warning || !strings.Contains(res.Detail, "profiles old, web name the agent-browser image") ||
		!strings.Contains(res.Detail, config.DefaultAgentImage) {
		t.Fatalf("%+v", res)
	}
	delete(cfg.Profiles, "web")
	delete(cfg.Profiles, "old")
	if res := checks[0].Run(ctx); res.Severity != doctor.OK {
		t.Fatalf("%+v", res)
	}
}
