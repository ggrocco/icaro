package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"icaro/internal/checks"
	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/store"
)

// The checks reporter (ADR 0061) publishes runs' status to the commits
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
		for _, c := range CheckReportChecks(context.Background(), a.Cfg, a.Store, a.Docker) {
			a.AddCheck(c)
		}
		return nil
	})
}

// checkRows is the store surface the check-reports doctor check reads.
type checkRows interface {
	PendingMigrations(ctx context.Context) (int, error)
	FailingChecks(ctx context.Context, before time.Time) ([]*store.RunCheck, error)
}

// failingFor is how long a check's reports may fail before the doctor
// warns: the reporter retries with backoff up to minutes, so an hour of
// failures is a forge that refuses, not one that blinked.
const failingFor = time.Hour

// CheckReportChecks is the CheckFactory form of the check-reports check
// (ADR 0061), for the daemon and for `icaro doctor` without a daemon.
func CheckReportChecks(_ context.Context, _ *config.Config, st *store.Store, _ *docker.Engine) []doctor.Check {
	return []doctor.Check{checkReportsCheck(st, time.Now)}
}

// checkReportsCheck warns about commit checks whose reports have failed
// for more than an hour: the commit shows a stale state.
func checkReportsCheck(st checkRows, now func() time.Time) doctor.Check {
	return doctor.Func("check reports", func(ctx context.Context) doctor.Result {
		if n, err := st.PendingMigrations(ctx); err != nil || n > 0 {
			return doctor.Result{Severity: doctor.Skipped, Detail: "database migrations pending"}
		}
		rows, err := st.FailingChecks(ctx, now().Add(-failingFor))
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: "cannot list checks: " + err.Error()}
		}
		if len(rows) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no commit check is failing to report"}
		}
		var parts []string
		for i, r := range rows {
			if i == 3 {
				parts = append(parts, fmt.Sprintf("and %d more", len(rows)-3))
				break
			}
			parts = append(parts, fmt.Sprintf("%s on run %s via %s.%s: %s", r.Name, r.RunID, r.Integration, r.Reporter, r.Error))
		}
		return doctor.Result{Severity: doctor.Warning,
			Detail: fmt.Sprintf("%d commit check(s) failing to report for over an hour, still retrying; check the integration's credentials and permissions: %s",
				len(rows), strings.Join(parts, "; "))}
	})
}
