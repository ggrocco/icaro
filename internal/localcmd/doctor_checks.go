package localcmd

import (
	"context"
	"fmt"
	"icaro/internal/app"
	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/memory"
	"icaro/internal/store"
	"time"
)

// The doctor's checks beyond the base set, each run against the local
// store and Docker engine, without a daemon.
func init() {
	extraDoctorChecks = append(extraDoctorChecks, memoryDoctorChecks, app.PreviewChecks, app.AgentStepsChecks, app.VaultChecks, app.BotChecks, app.ComputerChecks, app.CheckReportChecks, app.GitHubAppChecks)
}

// memoryDoctorChecks reports memories whose TTL passed but that were not
// purged (the daemon purges them every few minutes while running).
func memoryDoctorChecks(_ context.Context, _ *config.Config, st *store.Store, _ *docker.Engine) []doctor.Check {
	return []doctor.Check{doctor.Func("memory expiry", func(ctx context.Context) doctor.Result {
		if n, err := st.PendingMigrations(ctx); err != nil || n > 0 {
			return doctor.Result{Severity: doctor.Skipped, Detail: "database migrations pending"}
		}
		expired, err := st.ExpiredMemoryIDs(ctx, time.Now(), 10000)
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
		}
		n := 0
		for _, ids := range expired {
			n += len(ids)
		}
		if n == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no expired memories pending purge"}
		}
		return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf("%d expired memories not yet purged", n), Fix: func(ctx context.Context) (string, error) {
			purged, err := memory.New(st, nil, "").Expire(ctx)
			return fmt.Sprintf("purged %d", purged), err
		}}
	})}
}
