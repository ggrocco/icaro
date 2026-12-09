package app

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"

	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/doctor"
	"icaro/internal/store"
)

// botRows is the store surface the bot checks read.
type botRows interface {
	PendingMigrations(ctx context.Context) (int, error)
	ListBots(ctx context.Context, all bool) ([]*store.BotRow, error)
}

// BotChecks is the CheckFactory form of the bot checks (ADR 0051), for
// the daemon and for `icaro doctor` without a daemon.
func BotChecks(_ context.Context, cfg *config.Config, st *store.Store, _ *docker.Engine) []doctor.Check {
	return botChecks(cfg, st, runtime.GOOS)
}

func botChecks(cfg *config.Config, st botRows, goos string) []doctor.Check {
	return []doctor.Check{botProfilesCheck(cfg, st), botLoginsCheck(cfg), botHomesCheck(cfg, st, goos)}
}

// activeBots lists the bots that are not archived, or the result that
// ends the check instead: skipped while migrations are pending (the bots
// table may not exist yet), an error when the store cannot be read.
func activeBots(ctx context.Context, st botRows) ([]*store.BotRow, *doctor.Result) {
	if n, err := st.PendingMigrations(ctx); err != nil || n > 0 {
		return nil, &doctor.Result{Severity: doctor.Skipped, Detail: "database migrations pending"}
	}
	rows, err := st.ListBots(ctx, false)
	if err != nil {
		return nil, &doctor.Result{Severity: doctor.Error, Detail: "cannot list bots: " + err.Error()}
	}
	return rows, nil
}

// botProfilesCheck warns about bots whose profile is not in
// bots.profiles: their session refuses to start, so their messages fail.
func botProfilesCheck(cfg *config.Config, st botRows) doctor.Check {
	return doctor.Func("bot profiles", func(ctx context.Context) doctor.Result {
		bots, res := activeBots(ctx, st)
		if res != nil {
			return *res
		}
		var off []string
		for _, b := range bots {
			if !slices.Contains(cfg.Bots.Profiles, b.Profile) {
				off = append(off, fmt.Sprintf("%s (profile %s)", b.Name, b.Profile))
			}
		}
		if len(off) > 0 {
			return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf(
				"bots.profiles does not list the profile of %s, so they cannot start; move each with `icaro bot edit NAME --profile P` to a listed profile, list its profile, or archive it",
				strings.Join(off, ", "))}
		}
		if len(bots) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no bots"}
		}
		return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf("%d bot(s), each under a profile in bots.profiles", len(bots))}
	})
}

// botLoginsCheck reports whether each profile in bots.profiles can run a
// bot unattended: signed in or injecting an API key, with an allowlist
// that reaches the provider.
func botLoginsCheck(cfg *config.Config) doctor.Check {
	return doctor.Func("bot logins", func(context.Context) doctor.Result {
		if len(cfg.Bots.Profiles) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "bots are off: bots.profiles is empty"}
		}
		var probs, oks []string
		for _, name := range cfg.Bots.Profiles {
			prof := cfg.Profiles[name]
			agent, err := creds.LookupAgent(prof.Agent)
			if err != nil {
				probs = append(probs, fmt.Sprintf("profile %s: %v", name, err))
				continue
			}
			if p := profileProblems(cfg, name, prof, agent); len(p) > 0 {
				probs = append(probs, p...)
				continue
			}
			oks = append(oks, fmt.Sprintf("profile %s (%s) is ready", name, agent.Name))
		}
		if len(probs) > 0 {
			return doctor.Result{Severity: doctor.Warning, Detail: strings.Join(probs, "; ")}
		}
		return doctor.Result{Severity: doctor.OK, Detail: strings.Join(oks, "; ")}
	})
}

// overlayExpected reports whether new home layers are overlays under
// sessions.home_mode on goos (ADR 0012): always in overlay mode, on Linux
// in auto mode, never in copy mode.
func overlayExpected(mode, goos string) bool {
	switch mode {
	case creds.ModeOverlay:
		return true
	case creds.ModeCopy:
		return false
	}
	return goos == "linux"
}

// botHomesCheck warns about bot homes that fell back to a copy where
// overlays are expected (ADR 0051). A layer keeps its form, and a copy
// does not see a later `icaro login` of its profile.
func botHomesCheck(cfg *config.Config, st botRows, goos string) doctor.Check {
	homes := &creds.Homes{Layout: cfg.Layout()}
	return doctor.Func("bot homes", func(ctx context.Context) doctor.Result {
		bots, res := activeBots(ctx, st)
		if res != nil {
			return *res
		}
		var copies []string
		for _, b := range bots {
			if homes.BotHomeIsCopy(b.ID) {
				copies = append(copies, b.Name)
			}
		}
		switch {
		case len(copies) == 0:
			return doctor.Result{Severity: doctor.OK, Detail: "no bot home is a copy"}
		case !overlayExpected(cfg.Sessions.HomeMode, goos):
			return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf(
				"bot homes are copies on this host (%s); after `icaro login <profile>`, run `icaro bot reset-login NAME --yes` for each of its bots",
				strings.Join(copies, ", "))}
		}
		return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf(
			"the home of %s fell back to a copy, which keeps its form and does not see a new `icaro login`; after each login of its profile run `icaro bot reset-login NAME --yes`, and fix overlay support so new bots get an overlay",
			strings.Join(copies, ", "))}
	})
}
