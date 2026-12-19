package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/store"
)

// TestComputerChecks: the factory gives the four computer checks, in
// order, and without a store or Docker they skip rather than fail.
func TestComputerChecks(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Computers: config.ComputersConfig{Image: config.DefaultComputerImage,
		Profiles: map[string]config.ComputerProfile{"web": {}}}}
	checks := ComputerChecks(ctx, cfg, nil, nil)
	var names []string
	for _, c := range checks {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "desktop images,computer runtimes,computer images,computer egress" {
		t.Fatal(names)
	}
	for _, c := range checks[1:3] {
		if r := c.Run(ctx); r.Severity != doctor.Skipped || r.Detail != "docker unreachable" {
			t.Fatalf("%s: %+v", c.Name, r)
		}
	}
	// With a real store and an engine that cannot reach its daemon.
	st, _ := botStore(t)
	eng, err := docker.New("unix:///nonexistent.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	for _, c := range ComputerChecks(ctx, cfg, st, eng)[1:3] {
		if r := c.Run(ctx); r.Severity != doctor.Skipped || r.Detail != "docker unreachable" {
			t.Fatalf("%s: %+v", c.Name, r)
		}
	}
}

// TestDesktopImageCheck: a profile that still names the agent-browser
// image is warned about, by name, with the way out.
func TestDesktopImageCheck(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Profiles: map[string]config.ProfileConfig{
		"claude": {Image: config.DefaultAgentImage},
		"web":    {Image: "ghcr.io/ggrocco/icaro-agent-browser:v1.4.0", Desktop: &config.DesktopConfig{Enabled: true}},
		"old":    {Image: config.RetiredBrowserImage},
	}}
	c := desktopImageCheck(cfg)
	if c.Name != "desktop images" {
		t.Fatal(c.Name)
	}
	res := c.Run(ctx)
	if res.Severity != doctor.Warning || !strings.Contains(res.Detail, "profiles old, web name the agent-browser image") ||
		!strings.Contains(res.Detail, config.DefaultAgentImage) {
		t.Fatalf("%+v", res)
	}
	delete(cfg.Profiles, "web")
	delete(cfg.Profiles, "old")
	if res := c.Run(ctx); res.Severity != doctor.OK {
		t.Fatalf("%+v", res)
	}
}

// imagesFake answers ImageDigest from a map: a ref missing from it is
// docker.ErrNotFound.
type imagesFake struct {
	ping    error
	digests map[string]string
	err     error
}

func (f *imagesFake) Ping(context.Context) error { return f.ping }
func (f *imagesFake) ImageDigest(_ context.Context, ref string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if d, ok := f.digests[ref]; ok {
		return d, nil
	}
	return "", docker.ErrNotFound
}

type computerRowsFake struct {
	pending int
	err     error
	rows    []*store.ComputerRow
}

func (f *computerRowsFake) PendingMigrations(context.Context) (int, error) { return f.pending, nil }
func (f *computerRowsFake) ListComputers(context.Context, ...string) ([]*store.ComputerRow, error) {
	return f.rows, f.err
}

// TestComputerImageCheck: computers.image and every computer's pinned
// image should be registry digests, which can be verified against the
// release's signature; a local build is a warning, and a pinned local
// build that is gone is an error, since the computer cannot pull it back.
func TestComputerImageCheck(t *testing.T) {
	ctx := context.Background()
	const ref = "ghcr.io/ggrocco/icaro-computer:latest"
	const released = "ghcr.io/ggrocco/icaro-computer@sha256:aaaa"
	cfg := &config.Config{Computers: config.ComputersConfig{Image: ref}}
	img := &imagesFake{digests: map[string]string{}}
	rows := &computerRowsFake{}
	run := func() doctor.Result { t.Helper(); return computerImageCheck(cfg, rows, img).Run(ctx) }
	want := func(r doctor.Result, sev doctor.Severity, parts ...string) {
		t.Helper()
		if r.Severity != sev {
			t.Fatalf("severity %s, want %s: %s", r.Severity, sev, r.Detail)
		}
		for _, p := range parts {
			if !strings.Contains(r.Detail, p) {
				t.Fatalf("%q not in %q", p, r.Detail)
			}
		}
	}

	want(run(), doctor.OK, "no computer profiles")
	cfg.Computers.Profiles = map[string]config.ComputerProfile{"web": {}}
	img.ping = errors.New("down")
	want(run(), doctor.Skipped, "docker unreachable")
	if r := computerImageCheck(cfg, rows, nil).Run(ctx); r.Severity != doctor.Skipped {
		t.Fatalf("no engine: %+v", r)
	}
	img.ping = nil

	// Not pulled yet: fine, the first start pins it.
	want(run(), doctor.OK, ref+" is not pulled yet", "0 computer(s) pinned")
	img.err = errors.New("inspect failed")
	want(run(), doctor.Error, "computers.image "+ref+": inspect failed")
	img.err = nil

	// The released image, and computers pinned to it or not started yet.
	img.digests[ref] = released
	rows.rows = []*store.ComputerRow{{ID: "c1", OwnerKind: "bot", OwnerID: "b1", Image: released}, {ID: "c2", OwnerKind: "bot", OwnerID: "b2"}}
	want(run(), doctor.OK, ref+" is "+released, "1 computer(s) pinned by registry digest")

	// A local build configured, and a computer pinned to one.
	img.digests[ref] = "sha256:bbbb"
	rows.rows = append(rows.rows, &store.ComputerRow{ID: "c3", OwnerKind: "session", OwnerID: "s1", Image: "sha256:cccc"})
	img.digests["sha256:cccc"] = "sha256:cccc"
	want(run(), doctor.Warning, "computers.image "+ref+" (sha256:bbbb)", "computer c3 of session s1 (sha256:cccc)",
		"no registry digest", config.DefaultComputerImage, "reset those computers")

	// The pinned local build is gone: that computer cannot start.
	delete(img.digests, "sha256:cccc")
	want(run(), doctor.Error, "computer c3 of session s1 (sha256:cccc)", "cannot start until they are reset", "icaro bot computer reset")

	// A store that cannot be read, or is not migrated yet.
	rows.err = errors.New("locked")
	want(run(), doctor.Error, "cannot list computers: locked")
	rows.pending = 1
	want(run(), doctor.Skipped, "database migrations pending")

	// Without a store, computers.image alone is checked.
	img.digests[ref] = released
	if r := computerImageCheck(cfg, nil, img).Run(ctx); r.Severity != doctor.OK || !strings.Contains(r.Detail, ref+" is "+released) {
		t.Fatalf("no store: %+v", r)
	}
	if !container.IsRepoDigest(released) || container.IsRepoDigest("sha256:bbbb") {
		t.Fatal("IsRepoDigest")
	}
}

// TestComputerEgressCheck: "*" in a computer profile's egress is
// reported, as information, by profile (ADR 0053, settled question 1).
func TestComputerEgressCheck(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Computers: config.ComputersConfig{Profiles: map[string]config.ComputerProfile{
		"portal": {Egress: []string{"portal.vendor.com"}},
		"closed": {},
	}}}
	c := computerEgressCheck(cfg)
	if r := c.Run(ctx); r.Severity != doctor.OK || r.Detail != "no computer profile reaches every public host" {
		t.Fatalf("%+v", r)
	}
	cfg.Computers.Profiles["web"] = config.ComputerProfile{Egress: []string{"*"}}
	cfg.Computers.Profiles["news"] = config.ComputerProfile{Egress: []string{"example.com", "*"}}
	r := c.Run(ctx)
	if r.Severity != doctor.OK || !strings.Contains(r.Detail, `computer profiles news, web reach any public host ("*" in their egress)`) ||
		!strings.Contains(r.Detail, "untrusted input") || !strings.Contains(r.Detail, "private, loopback and metadata addresses stay blocked") {
		t.Fatalf("%+v", r)
	}
}
