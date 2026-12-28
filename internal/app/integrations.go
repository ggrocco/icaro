package app

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"

	"icaro/internal/checks"
	"icaro/internal/config"
	"icaro/internal/githubapp"
	"icaro/internal/integration"
	"icaro/internal/scheduler"
	"icaro/internal/secrets"
	"icaro/internal/service/integrationsvc"
	"icaro/internal/workflow"
)

// integrationsArea holds the Phase 3 components of one App.
type integrationsArea struct {
	hub   *integration.Hub
	sched *scheduler.Scheduler
	rerun *checks.Rerunner
}

var integrationAreas sync.Map // *App -> *integrationsArea

func init() {
	RegisterWirer(50, "integrations", func(_ context.Context, a *App) error {
		settings := func(name string) config.IntegrationConfig { return a.Cfg.Integrations[name] }
		o := integration.HubOptions{
			Dir: a.Layout.Integrations(), Store: a.Store, Secrets: a.Secrets,
			Webhooks: a.Cfg.Webhooks, Settings: settings, Log: a.Log.With("component", "integrations"),
		}
		// Re-run on a GitHub check run reruns the run (ADR 0061); its
		// catalog and enqueuer are set below, before anything runs.
		rerun := &checks.Rerunner{Store: a.Store, Log: a.Log.With("component", "checks")}
		if a.Store != nil {
			// GitHub App installation events keep their record current.
			o.Observers = append(o.Observers, &githubapp.Installations{Store: a.Store, Log: a.Log.With("component", "github-app")}, rerun)
		}
		if a.Secrets != nil {
			rerun.AppID = githubAppID(a.Secrets, settings)
		}
		var apps *githubapp.Provider
		if a.Secrets != nil {
			// The GitHub App provider (ADR 0041) mints installation tokens
			// for actions whose auth is github-app.
			apps = githubapp.New(githubapp.Options{Secrets: a.Secrets, Log: a.Log.With("component", "github-app")})
			a.Add(apps)
			o.Apps = apps
		}
		hub := integration.NewHub(o)
		if apps != nil {
			// The repository cache fetches GitHub repositories with a read
			// token when the App can read them (ADR 0041).
			a.RepoAuth = &githubapp.RepoAuth{Tokens: apps, Targets: hub}
		}
		rerun.Catalog = hub.Catalog()
		sched := scheduler.New(scheduler.Options{Store: a.Store, Log: a.Log.With("component", "scheduler")})
		sched.SetSpecSource(integration.StoreSpecs{Store: a.Store})
		integrationAreas.Store(a, &integrationsArea{hub: hub, sched: sched, rerun: rerun})
		a.Add(hub)
		a.Add(sched)
		svc := integrationsvc.Options{Hub: hub, Credentials: a.Secrets, Schedules: sched, PublicURL: a.Cfg.Daemon.PublicURL}
		if apps != nil {
			// GitHub App setup and status (ADR 0041, Phase 18 Part B).
			so := githubapp.SetupOptions{
				Target: hub.AppTarget,
				SaveCredential: func(ctx context.Context, integ, name, value string) error {
					_, err := hub.AddCredential(ctx, a.Secrets, integ, name, value, nil)
					return err
				},
				Secrets: a.Secrets, Tokens: apps, PublicURL: a.Cfg.Daemon.PublicURL,
				UIBase: func() (string, error) { return openUI(a) },
				Log:    a.Log.With("component", "github-app"),
			}
			if a.Store != nil {
				so.Store = a.Store
			}
			if a.Store != nil && a.Key != nil {
				// GitHub step access (ADR 0041): grants for image steps,
				// served by the workflows profile's relay.
				a.GitHubSteps = &githubapp.Steps{
					Store: a.Store, Key: a.Key, Tokens: apps, Targets: hub,
					Profile: a.Cfg.Workflows.Profile, Log: a.Log.With("component", "github-steps"),
				}
				a.Add(a.GitHubSteps)
			}
			setup := githubapp.NewSetup(so)
			a.Add(setup)
			svc.GitHubApps = setup
			for _, c := range setup.DoctorChecks("github") {
				a.AddCheck(c)
			}
		}
		a.API.IntegrationRoutes(integrationsvc.New(svc))
		for _, c := range integration.DoctorChecks(a.Layout.Integrations(), a.Store, a.Cfg.Daemon.PublicURL) {
			a.AddCheck(c)
		}
		return nil
	})
}

// IntegrationHub returns the app's integration hub: workflow.Catalog via
// Catalog() and the `uses:` executor via Executor().
func IntegrationHub(a *App) *integration.Hub {
	if v, ok := integrationAreas.Load(a); ok {
		return v.(*integrationsArea).hub
	}
	return nil
}

// Scheduler returns the app's cron scheduler.
func Scheduler(a *App) *scheduler.Scheduler {
	if v, ok := integrationAreas.Load(a); ok {
		return v.(*integrationsArea).sched
	}
	return nil
}

// SetWorkflowEngine connects the workflow service to the webhook router
// and the scheduler. Until it is called, deliveries are recorded with
// "workflow engine is not wired" and cron fires wait. src may be nil to
// keep reading active workflows from the store.
func SetWorkflowEngine(a *App, e workflow.Enqueuer, src workflow.SpecSource) {
	v, ok := integrationAreas.Load(a)
	if !ok {
		return
	}
	area := v.(*integrationsArea)
	area.hub.SetEnqueuer(e)
	area.sched.SetEnqueuer(e)
	area.rerun.Enqueue = e
	if src != nil {
		area.hub.SetSpecSource(src)
		area.sched.SetSpecSource(src)
	}
}

// appCredentials is the secret store surface githubAppID reads.
type appCredentials interface {
	ResolveFor(ctx context.Context, name, host string) (string, error)
}

// githubAppID resolves github.app_id for the host GitHub's actions go to:
// integrations.github.base_url's, or api.github.com.
func githubAppID(sec appCredentials, settings func(string) config.IntegrationConfig) checks.AppID {
	return func(ctx context.Context) (string, error) {
		host := "api.github.com"
		if u, err := url.Parse(settings("github").BaseURL); err == nil && u.Hostname() != "" {
			host = strings.ToLower(u.Hostname())
		}
		id, err := sec.ResolveFor(ctx, "github."+integration.CredAppID, host)
		if errors.Is(err, secrets.ErrNotFound) {
			return "", nil
		}
		return strings.TrimSpace(id), err
	}
}
