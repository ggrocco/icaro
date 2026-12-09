package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/creds"
	"icaro/internal/doctor"
	"icaro/internal/store"
)

// botStore opens a migrated store and creates bots named name=profile;
// a name starting with "old-" is archived.
func botStore(t *testing.T, bots ...string) (*store.Store, map[string]*store.BotRow) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows := map[string]*store.BotRow{}
	for _, b := range bots {
		name, profile, _ := strings.Cut(b, "=")
		row := &store.BotRow{Name: name, Profile: profile}
		if err := st.CreateBot(ctx, row); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(name, "old-") {
			if err := st.SetBotStatus(ctx, row.ID, store.BotArchived, store.BotActive); err != nil {
				t.Fatal(err)
			}
		}
		rows[name] = row
	}
	return st, rows
}

// brokenBots fails the store reads the bot checks make.
type brokenBots struct {
	pending int
	migErr  error
	listErr error
}

func (b brokenBots) PendingMigrations(context.Context) (int, error) { return b.pending, b.migErr }

func (b brokenBots) ListBots(context.Context, bool) ([]*store.BotRow, error) { return nil, b.listErr }

func checkNamed(t *testing.T, checks []doctor.Check, name string) doctor.Check {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q", name)
	return doctor.Check{}
}

func TestBotChecksFactory(t *testing.T) {
	cfg := testConfig(t, "")
	st, _ := botStore(t)
	got := checkNames(BotChecks(context.Background(), cfg, st, nil))
	if strings.Join(got, ",") != "bot profiles,bot logins,bot homes" {
		t.Fatal(got)
	}
}

// The checks that read bots skip while migrations are pending and report
// a store they cannot read.
func TestBotChecksStoreFailures(t *testing.T) {
	cfg := testConfig(t, "")
	ctx := context.Background()
	for _, name := range []string{"bot profiles", "bot homes"} {
		for _, st := range []brokenBots{{pending: 1}, {migErr: errors.New("locked")}} {
			if r := checkNamed(t, botChecks(cfg, st, "linux"), name).Run(ctx); r.Severity != doctor.Skipped || r.Detail != "database migrations pending" {
				t.Errorf("%s %+v: %+v", name, st, r)
			}
		}
		st := brokenBots{listErr: errors.New("disk on fire")}
		if r := checkNamed(t, botChecks(cfg, st, "linux"), name).Run(ctx); r.Severity != doctor.Error || r.Detail != "cannot list bots: disk on fire" {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestBotProfilesCheck(t *testing.T) {
	cfg := testConfig(t, "")
	ctx := context.Background()
	empty, _ := botStore(t)
	if r := botProfilesCheck(cfg, empty).Run(ctx); r.Severity != doctor.OK || r.Detail != "no bots" {
		t.Fatalf("%+v", r)
	}
	st, _ := botStore(t, "alpha=claude", "beta=coder", "old-gamma=coder")
	cfg.Bots.Profiles = []string{"claude"}
	r := botProfilesCheck(cfg, st).Run(ctx)
	if r.Severity != doctor.Warning || !strings.Contains(r.Detail, "of beta (profile coder), so they cannot start") ||
		strings.Contains(r.Detail, "alpha") || strings.Contains(r.Detail, "gamma") ||
		!strings.Contains(r.Detail, "icaro bot edit NAME --profile P") {
		t.Fatalf("%+v", r)
	}
	cfg.Bots.Profiles = append(cfg.Bots.Profiles, "coder")
	if r := botProfilesCheck(cfg, st).Run(ctx); r.Severity != doctor.OK || r.Detail != "2 bot(s), each under a profile in bots.profiles" {
		t.Fatalf("%+v", r)
	}
}

func TestBotLoginsCheck(t *testing.T) {
	cfg := testConfig(t, "")
	ctx := context.Background()
	if r := botLoginsCheck(cfg).Run(ctx); r.Severity != doctor.OK || r.Detail != "bots are off: bots.profiles is empty" {
		t.Fatalf("%+v", r)
	}
	cfg.Profiles["coder"] = config.ProfileConfig{Agent: "codex", Inject: map[string]string{"openai": "key"}}
	cfg.Profiles["vim"] = config.ProfileConfig{Agent: "vim"}
	cfg.Bots.Profiles = []string{"claude", "coder", "vim"}
	// claude is not signed in; coder injects a key; vim is no agent the
	// catalog knows.
	r := botLoginsCheck(cfg).Run(ctx)
	if r.Severity != doctor.Warning || !strings.Contains(r.Detail, "icaro login claude") ||
		!strings.Contains(r.Detail, "profile vim: unknown agent") || strings.Contains(r.Detail, "coder") {
		t.Fatalf("%+v", r)
	}
	seed := (&creds.Homes{Layout: cfg.Layout()}).SeedDir("claude")
	if err := os.MkdirAll(filepath.Join(seed, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".claude", ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Bots.Profiles = []string{"claude", "coder"}
	if r := botLoginsCheck(cfg).Run(ctx); r.Severity != doctor.OK || r.Detail != "profile claude (claude) is ready; profile coder (codex) is ready" {
		t.Fatalf("%+v", r)
	}
}

func TestOverlayExpected(t *testing.T) {
	for _, c := range []struct {
		mode, goos string
		want       bool
	}{
		{creds.ModeOverlay, "darwin", true},
		{creds.ModeOverlay, "linux", true},
		{creds.ModeCopy, "linux", false},
		{creds.ModeAuto, "linux", true},
		{"", "linux", true},
		{creds.ModeAuto, "darwin", false},
		{"", "windows", false},
	} {
		if got := overlayExpected(c.mode, c.goos); got != c.want {
			t.Errorf("overlayExpected(%q, %q) = %v", c.mode, c.goos, got)
		}
	}
}

func TestBotHomesCheck(t *testing.T) {
	cfg := testConfig(t, "")
	ctx := context.Background()
	st, bots := botStore(t, "alpha=claude", "beta=claude", "old-gamma=claude")
	run := func(mode, goos string) doctor.Result {
		cfg.Sessions.HomeMode = mode
		return botHomesCheck(cfg, st, goos).Run(ctx)
	}
	// No bot has started yet, so none has a home.
	if r := run(creds.ModeAuto, "linux"); r.Severity != doctor.OK || r.Detail != "no bot home is a copy" {
		t.Fatalf("%+v", r)
	}
	homes := &creds.Homes{Layout: cfg.Layout()}
	layer := func(bot, dir string) {
		if err := os.MkdirAll(filepath.Join(homes.BotHome(bots[bot].ID), dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	layer("beta", "upper") // an overlay
	if r := run(creds.ModeAuto, "linux"); r.Severity != doctor.OK || r.Detail != "no bot home is a copy" {
		t.Fatalf("an overlay is not a copy: %+v", r)
	}
	layer("alpha", "home")     // a copy
	layer("old-gamma", "home") // archived: not looked at
	for _, c := range []struct{ mode, goos string }{{creds.ModeAuto, "linux"}, {creds.ModeOverlay, "darwin"}} {
		r := run(c.mode, c.goos)
		if r.Severity != doctor.Warning || !strings.HasPrefix(r.Detail, "the home of alpha fell back to a copy") ||
			!strings.Contains(r.Detail, "icaro bot reset-login NAME --yes") {
			t.Fatalf("%v: %+v", c, r)
		}
	}
	// Where copies are the norm, a copy is no warning, but its login
	// still needs a reset after each `icaro login`.
	for _, c := range []struct{ mode, goos string }{{creds.ModeAuto, "darwin"}, {creds.ModeCopy, "linux"}} {
		r := run(c.mode, c.goos)
		if r.Severity != doctor.OK || !strings.HasPrefix(r.Detail, "bot homes are copies on this host (alpha);") {
			t.Fatalf("%v: %+v", c, r)
		}
	}
}
