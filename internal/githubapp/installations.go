package githubapp

import (
	"context"
	"log/slog"
	"strings"

	"icaro/internal/integration"
	"icaro/internal/store"
)

// InstallationStore is the slice of the store the recorder writes.
type InstallationStore interface {
	PutGitHubInstallation(ctx context.Context, in *store.GitHubInstallation) error
}

// Installations keeps the github_installations record current from the
// github integration's installation and installation_repositories events
// (ADR 0041). It observes the webhook pipeline and never fails a delivery.
type Installations struct {
	Store InstallationStore
	Log   *slog.Logger
}

var _ integration.EventObserver = (*Installations)(nil)

// ObserveEvents records every installation event of a github delivery.
// It starts nothing, so it reports no results.
func (r *Installations) ObserveEvents(ctx context.Context, integ, _ string, events []integration.EventResult) []integration.WorkflowResult {
	if integ != "github" || r.Store == nil {
		return nil
	}
	for _, ev := range events {
		if ev.Error != "" || !strings.HasPrefix(ev.Event, "installation") {
			continue
		}
		id := installationID(ev.Payload["installation_id"])
		if id <= 0 {
			continue
		}
		row := &store.GitHubInstallation{
			ID:                  id,
			Account:             str(ev.Payload["account"]),
			TargetType:          str(ev.Payload["target_type"]),
			RepositorySelection: str(ev.Payload["repository_selection"]),
			Suspended:           ev.Payload["suspended"] == true,
			Removed:             ev.Event == "installation.deleted",
		}
		if err := r.Store.PutGitHubInstallation(ctx, row); err != nil && r.Log != nil {
			r.Log.Warn("record github installation", "installation", id, "event", ev.Event, "err", err)
		}
	}
	return nil
}

func installationID(v any) int64 {
	if f, ok := v.(float64); ok && f > 0 && f < 1<<53 {
		return int64(f)
	}
	return 0
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
