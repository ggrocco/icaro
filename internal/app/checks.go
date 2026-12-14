package app

import (
	"context"

	"icaro/internal/checks"
)

// The checks reporter (ADR 0060) publishes runs' status to the commits
// they are about, through the integrations' checks reporters. It needs
// the integration hub (50) and the workflow event bus (60).
func init() {
	RegisterWirer(66, "checks", func(_ context.Context, a *App) error {
		hub := IntegrationHub(a)
		if hub == nil || a.Workflows.Events == nil {
			return nil
		}
		o := checks.Options{
			Store: a.Store, Events: a.Workflows.Events, Publisher: hub.Executor(), Catalog: hub.Catalog(),
			PublicURL: a.Cfg.Daemon.PublicURL, Log: a.Log,
		}
		if a.Secrets != nil {
			o.Secrets = a.Secrets
		}
		a.Add(checks.New(o))
		return nil
	})
}
