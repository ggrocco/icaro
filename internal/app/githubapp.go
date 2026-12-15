package app

import (
	"context"
	"errors"

	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/githubapp"
	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/store"
)

// GitHubAppChecks is the CheckFactory form of the GitHub App checks (ADR
// 0041), for `icaro doctor` without a daemon. Each check opens the secret
// store when it runs: a master key that cannot be loaded skips them (the
// master key check reports why).
func GitHubAppChecks(_ context.Context, cfg *config.Config, st *store.Store, _ *docker.Engine) []doctor.Check {
	open := func(ctx context.Context) (*githubapp.Setup, error) {
		if st == nil {
			return nil, errors.New("no database")
		}
		key, _, err := secrets.LoadMasterKey(ctx, secrets.KeyOptions{Dir: cfg.Layout().Secrets(), Keyring: secrets.DefaultKeyring(nil)})
		if err != nil {
			return nil, err
		}
		return offlineSetup(cfg, st, secrets.New(st, key)), nil
	}
	return lazyChecks(open, githubapp.CheckNames)
}

// offlineSetup builds the GitHub App setup over the integrations on disk,
// for its doctor checks.
func offlineSetup(cfg *config.Config, st *store.Store, sec *secrets.Store) *githubapp.Setup {
	settings := func(name string) config.IntegrationConfig { return cfg.Integrations[name] }
	hub := integration.NewHub(integration.HubOptions{Dir: cfg.Layout().Integrations(), Store: st, Secrets: sec, Settings: settings})
	return githubapp.NewSetup(githubapp.SetupOptions{Target: hub.AppTarget, Secrets: sec, Store: st, PublicURL: cfg.Daemon.PublicURL})
}

// lazyChecks are the named checks of a setup opened when each one runs.
func lazyChecks(open func(context.Context) (*githubapp.Setup, error), names []string) []doctor.Check {
	out := make([]doctor.Check, 0, len(names))
	for i, name := range names {
		out = append(out, doctor.Func(name, func(ctx context.Context) doctor.Result {
			s, err := open(ctx)
			if err != nil {
				return doctor.Result{Severity: doctor.Skipped, Detail: "cannot open the secret store: " + err.Error()}
			}
			return s.DoctorChecks("github")[i].Run(ctx)
		}))
	}
	return out
}
