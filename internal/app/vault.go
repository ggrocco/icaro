package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"icaro/internal/api"
	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/service/desktopsvc"
	"icaro/internal/service/vaultsvc"
	"icaro/internal/store"
	"icaro/internal/vault"
)

// vaultPruneEvery is how often audit retention runs.
var vaultPruneEvery = time.Hour

func init() {
	// After memory (40): the vault's tools join the per-session MCP server.
	RegisterWirer(41, "vault", func(_ context.Context, a *App) error {
		a.Vault = vault.New(a.Store, a.Key)
		// Every redactor built from the secret store (step logs, captured
		// outputs, integration responses, assistant logs) also hides
		// vault values, which an agent may have typed or echoed.
		if a.Secrets != nil {
			a.Secrets.AddRedactionSource(a.Vault.Values)
		}
		if a.Memory != nil {
			vault.RegisterSessionTools(a.Memory.SessionServer(), a.Vault)
		}
		api.RegisterVault(a.API, vaultsvc.New(a.Vault))
		if a.Sessions != nil {
			// The desktop viewer's opens, and who took control, land in
			// the vault's audit trail.
			a.Desktops = desktopsvc.New(a.Sessions, a.Vault)
			api.RegisterDesktop(a.API, a.Desktops)
		}
		a.AddCheck(VaultCheck(a.Vault))
		a.Add(&vaultPruner{v: a.Vault, retention: a.Cfg.Vault.AuditRetention, log: a.Log.With("component", "vault")})
		return nil
	})
}

// VaultCheck warns about entries no session can read.
func VaultCheck(v *vault.Service) doctor.Check {
	return doctor.Check{Name: "vault grants", Run: func(ctx context.Context) doctor.Result {
		names, err := v.Ungranted(ctx)
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: "cannot read the vault: " + err.Error()}
		}
		if len(names) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "every vault entry is granted to a profile"}
		}
		return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf(
			"no session can read %s; grant it with `icaro vault grant NAME --profile P`, or remove it", strings.Join(names, ", "))}
	}}
}

// VaultChecks is the offline doctor's vault check. It reads only names and
// grants, so it needs no master key.
func VaultChecks(_ context.Context, _ *config.Config, st *store.Store, _ *docker.Engine) []doctor.Check {
	return []doctor.Check{VaultCheck(vault.New(st, nil))}
}
