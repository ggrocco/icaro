package app

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/crypto"
	"icaro/internal/doctor"
	"icaro/internal/memory"
	"icaro/internal/secrets"
	"icaro/internal/service/secretsvc"
	"icaro/internal/service/sessionsvc"
	"icaro/internal/session"
	"icaro/internal/store"
)

func init() {
	RegisterWirer(20, "sessions", func(_ context.Context, a *App) error {
		a.Egress = &container.DockerEgress{Engine: a.Docker, HelperImage: a.Cfg.Docker.HelperImage, Namespace: container.Namespace(a.Cfg.Home), Log: a.Log}
		a.Images = &container.Images{Engine: a.Docker, Pins: a.Store}
		a.Homes = &creds.Homes{Layout: a.Layout, Mode: a.Cfg.Sessions.HomeMode, Volumes: a.Docker}
		// Preview and Memory hooks are attached by their wirers (orders 30
		// and 40) through a.Sessions.SetPreviewHook / SetMemoryAttacher.
		a.Sessions = session.New(session.Options{
			Store: a.Store, Config: a.Cfg, Engine: a.Docker, Egress: a.Egress, Homes: a.Homes, Images: a.Images, Log: a.Log,
			Execer:   a.Docker, // assistant turns (ADR 0035)
			RepoAuth: repoAuth{a},
		})
		a.SessionSvc = sessionsvc.New(sessionsvc.Deps{
			Sessions: a.Sessions, Egress: a.Egress, Images: a.Images, Homes: a.Homes, Config: a.Cfg,
		})
		a.API.RegisterSessions(a.SessionSvc, secretsvc.New(a.Secrets))
		a.Add(&dockerGated{name: "sessions", docker: a.Docker, log: a.Log, run: a.Sessions.Run})
		for _, c := range SessionChecks(a.Cfg, a.Store, a.Docker) {
			a.AddCheck(c)
		}
		return nil
	})
}

// MemorySocketCheck warns when ICARO_HOME is so long that a session's
// memory MCP socket path would exceed the Unix socket limit: such
// sessions would start without shared memory (ADR 0019).
func MemorySocketCheck(cfg *config.Config) doctor.Check {
	return doctor.Func("memory socket path", func(context.Context) doctor.Result {
		// Session ids are 26-character ULIDs.
		p := session.MemorySocketPath(cfg.Layout(), strings.Repeat("0", 26))
		if len(p) >= memory.MaxSocketPath {
			return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf(
				"session memory sockets (%s) are %d bytes, over the %d-byte Unix socket limit, so sessions start without shared memory; use a shorter ICARO_HOME",
				p, len(p), memory.MaxSocketPath-1)}
		}
		return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf("%d of %d bytes", len(p), memory.MaxSocketPath-1)}
	})
}

// SessionChecks are the Phase 1 doctor checks: the master key backend,
// the memory socket path, credential injection (ADR 0028), orphaned
// sessions and pinned images.
func SessionChecks(cfg *config.Config, st *store.Store, eng *docker.Engine) []doctor.Check {
	checks := []doctor.Check{doctor.Func("master key", func(ctx context.Context) doctor.Result {
		dir := cfg.Layout().Secrets()
		_, info, err := secrets.LoadMasterKey(ctx, secrets.KeyOptions{Dir: dir, Keyring: secrets.DefaultKeyring(nil)})
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
		}
		// Loading moves a plaintext key into a backend when one is
		// available; one still on disk (no backend, or ICARO_MASTER_KEY
		// in use) can decrypt every secret. This also covers the only
		// case LoadMasterKey warns about.
		if legacy := secrets.LegacyKeyPath(dir); fileExists(legacy) {
			fix := secrets.LegacyKeyMigration
			if info.Backend == secrets.BackendEnv {
				fix = crypto.MasterKeyEnv + " is set, so the file is not used: delete it if it holds the same key, otherwise unset " + crypto.MasterKeyEnv + " and " + fix
			}
			return doctor.Result{Severity: doctor.Error, Detail: "a plaintext master key is on disk at " + legacy + "; " + fix}
		}
		return doctor.Result{Severity: doctor.OK, Detail: "stored in " + info.Backend}
	}), MemorySocketCheck(cfg)}
	if st == nil {
		return checks
	}
	checks = append(checks, InjectCheck(cfg, st))
	checks = append(checks, doctor.Func("orphaned sessions", func(ctx context.Context) doctor.Result {
		rows, err := st.ListSessions(ctx, store.SessionFilter{Statuses: []string{session.StatusOrphaned}})
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
		}
		if len(rows) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "none"}
		}
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.ID+" ("+r.Error+")")
		}
		res := doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf("%d orphaned: %s; `icaro session start <id>` re-attaches, --fix cleans up", len(rows), strings.Join(ids, ", "))}
		if eng != nil {
			res.Fix = func(ctx context.Context) (string, error) {
				cleaned := 0
				for _, r := range rows {
					ok, err := session.CleanupOrphan(ctx, st, eng, r.ID)
					if err != nil {
						return "", err
					}
					if ok {
						cleaned++
					}
				}
				msg := fmt.Sprintf("cleaned up %d session(s); worktrees kept", cleaned)
				if skipped := len(rows) - cleaned; skipped > 0 {
					msg += fmt.Sprintf("; skipped %d no longer orphaned", skipped)
				}
				return msg, nil
			}
		}
		return res
	}))
	checks = append(checks, container.EgressPrivateHostsCheck(profileEgress(cfg), net.DefaultResolver))
	if eng != nil {
		checks = append(checks, container.EgressNetworkCheck(eng), container.RuntimeCheck(eng, profileRuntimes(cfg)))
		imgs := &container.Images{Engine: eng, Pins: st}
		checks = append(checks, doctor.Func("pinned images", func(ctx context.Context) doctor.Result {
			if err := eng.Ping(ctx); err != nil {
				return doctor.Result{Severity: doctor.Skipped, Detail: "docker unreachable"}
			}
			probs, err := imgs.Verify(ctx)
			if err != nil {
				return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
			}
			if len(probs) == 0 {
				return doctor.Result{Severity: doctor.OK, Detail: "every pinned digest is present"}
			}
			var parts []string
			for _, p := range probs {
				parts = append(parts, p.Ref+": "+p.Reason)
			}
			return doctor.Result{Severity: doctor.Error, Detail: "unverified image: " + strings.Join(parts, "; "), Fix: func(ctx context.Context) (string, error) {
				for _, p := range probs {
					if err := imgs.Repair(ctx, p); err != nil {
						return "", err
					}
				}
				return fmt.Sprintf("re-pulled %d image(s) by digest", len(probs)), nil
			}}
		}))
	}
	return checks
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// profileRuntimes maps each profile that sets an OCI runtime to it.
// profileEgress maps each profile to its egress allowlist.
func profileEgress(cfg *config.Config) map[string][]string {
	out := make(map[string][]string, len(cfg.Profiles))
	for name, p := range cfg.Profiles {
		out[name] = p.Egress
	}
	return out
}

func profileRuntimes(cfg *config.Config) map[string]string {
	out := map[string]string{}
	for name, p := range cfg.Profiles {
		if p.Runtime != "" {
			out[name] = p.Runtime
		}
	}
	return out
}

// repoAuth authorizes the repository cache's GitHub fetches with the
// App's read token (ADR 0041). The integrations wirer (50) builds the
// authorizer after the sessions (20), so it is read per fetch.
type repoAuth struct{ a *App }

func (r repoAuth) FetchHeader(ctx context.Context, source string) (string, error) {
	if r.a.RepoAuth == nil {
		return "", nil
	}
	return r.a.RepoAuth.FetchHeader(ctx, source)
}
