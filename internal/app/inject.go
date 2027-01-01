package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/doctor"
	"icaro/internal/inject"
	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/store"
)

func init() {
	// After sessions (20): the injector authorises tokens against the
	// session spine and configures the egress proxies it built.
	RegisterWirer(25, "inject", func(_ context.Context, a *App) error {
		relays := RelayProfiles(a.Cfg)
		profiles := map[string]map[string]string{}
		for k, v := range relays {
			profiles[k] = v
		}
		// The workflows profile's socket serves image steps' GitHub access
		// (ADR 0041), and each agent profile's its agent steps' (ADR 0063
		// §7); their proxies get the relay once the GitHub App is
		// configured, checked whenever a proxy is set up.
		github := map[string]bool{}
		if a.Secrets != nil && a.Store != nil {
			for _, p := range append([]string{a.Cfg.Workflows.Profile}, a.Cfg.Workflows.AgentProfiles...) {
				if p == "" {
					continue
				}
				github[p] = true
				if _, ok := profiles[p]; !ok {
					profiles[p] = map[string]string{}
				}
			}
		}
		if len(profiles) == 0 {
			return nil // ADR 0005 behaviour for every profile
		}
		uid, gid := a.Sessions.ContainerIDs()
		run := a.Layout.RunDir()
		a.Egress.InjectDir = func(profile string) string {
			if _, ok := relays[profile]; ok {
				return container.InjectSocketDir(run, profile)
			}
			if github[profile] && githubAppConfigured(a) {
				return container.InjectSocketDir(run, profile)
			}
			return ""
		}
		a.Egress.InjectUser = fmt.Sprintf("%d:%d", uid, gid)
		a.Add(&inject.Server{
			Profiles:   profiles,
			SocketPath: func(profile string) string { return InjectSocketPath(a.Cfg, profile) },
			Auth:       a.Sessions,
			Keys:       a.Secrets,
			Audit:      &inject.FileAudit{Dir: filepath.Join(a.Layout.Logs(), "inject"), Log: a.Log},
			Log:        a.Log,
			MCP:        relayMCP{a},
			GitHub:     relayGitHub{a},
			UID:        uid, GID: gid,
		})
		return nil
	})
}

// InjectProfiles returns the profiles that inject credentials (ADR 0028),
// each with its provider -> secret map.
func InjectProfiles(cfg *config.Config) map[string]map[string]string {
	out := map[string]map[string]string{}
	for name, p := range cfg.Profiles {
		if len(p.Inject) > 0 {
			out[name] = p.Inject
		}
	}
	return out
}

// RelayProfiles are the profiles whose egress proxy runs the relay to the
// daemon: those that inject credentials, and those on a microVM runtime,
// whose sessions reach their MCP server through it (ADR 0048). A
// microVM profile without inject has an empty provider map.
func RelayProfiles(cfg *config.Config) map[string]map[string]string {
	out := InjectProfiles(cfg)
	for name, p := range cfg.Profiles {
		if _, ok := out[name]; !ok && container.IsMicroVM(p.Runtime) {
			out[name] = map[string]string{}
		}
	}
	return out
}

// relayMCP serves a microVM session's MCP server on the relay, scoped
// like its socket: an agent session's memory server (with the vault
// tools), and a bot session's bot server. Memory (40) and bots (42) are
// wired after this, so they are read per request.
type relayMCP struct{ a *App }

func (r relayMCP) SessionMCP(ctx context.Context, sessionID string) (http.Handler, error) {
	if r.a.Memory == nil && r.a.BotTools == nil {
		return nil, inject.ErrNoMCP
	}
	id, err := r.a.Sessions.MCPIdentity(ctx, sessionID)
	switch {
	case err != nil:
		return nil, err
	case id.BotID != "":
		if r.a.BotTools == nil {
			return nil, inject.ErrNoMCP
		}
		return r.a.BotTools.BotHandler(id)
	case r.a.Memory == nil:
		return nil, inject.ErrNoMCP
	}
	return r.a.Memory.SessionHandler(id)
}

// githubAppConfigured reports whether the github integration has an App
// id, so GitHub step access can work.
func githubAppConfigured(a *App) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := a.Store.GetSecret(ctx, "github."+integration.CredAppID)
	return err == nil
}

// relayGitHub serves steps' GitHub access on the relay (ADR 0041).
// The integrations wirer (50) builds the grants after this, so they are
// read per request.
type relayGitHub struct{ a *App }

var errNoGitHubSteps = fmt.Errorf("%w: GitHub step access is not enabled (no GitHub App provider)", inject.ErrRefused)

func (r relayGitHub) AuthorizeGitHub(ctx context.Context, profile, token string) (inject.GitHubGrant, error) {
	if r.a.GitHubSteps == nil {
		return inject.GitHubGrant{}, errNoGitHubSteps
	}
	return r.a.GitHubSteps.AuthorizeGitHub(ctx, profile, token)
}

func (r relayGitHub) GitHubToken(ctx context.Context, g inject.GitHubGrant, repo string, git bool) (string, error) {
	if r.a.GitHubSteps == nil {
		return "", errNoGitHubSteps
	}
	return r.a.GitHubSteps.GitHubToken(ctx, g, repo, git)
}

func (r relayGitHub) GitHubUpstream(ctx context.Context) (inject.GitHubUpstream, error) {
	if r.a.GitHubSteps == nil {
		return inject.GitHubUpstream{}, errNoGitHubSteps
	}
	return r.a.GitHubSteps.GitHubUpstream(ctx)
}

// InjectSocketPath is the host path of a profile's injection socket.
func InjectSocketPath(cfg *config.Config, profile string) string {
	return filepath.Join(container.InjectSocketDir(cfg.Layout().RunDir(), profile), container.InjectSocketName)
}

// InjectCheck warns about profiles whose credential injection cannot work:
// a secret that does not exist, a secret not bound to its provider's API
// host (the injector refuses to send it anywhere else), or a socket path
// over the Unix limit.
func InjectCheck(cfg *config.Config, st *store.Store) doctor.Check {
	return doctor.Func("credential injection", func(ctx context.Context) doctor.Result {
		profiles := InjectProfiles(cfg)
		if len(profiles) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no profile injects credentials"}
		}
		names := make([]string, 0, len(profiles))
		for n := range profiles {
			names = append(names, n)
		}
		sort.Strings(names)
		var probs []string
		for _, name := range names {
			if p := InjectSocketPath(cfg, name); len(p) >= inject.MaxSocketPath {
				probs = append(probs, fmt.Sprintf("profile %s: socket %s is over the %d-byte Unix limit; use a shorter ICARO_HOME", name, p, inject.MaxSocketPath-1))
			}
			provs := make([]string, 0, len(profiles[name]))
			for prov := range profiles[name] {
				provs = append(provs, prov)
			}
			sort.Strings(provs)
			for _, prov := range provs {
				secret := profiles[name][prov]
				host := providerHost(prov)
				row, err := st.GetSecret(ctx, secret)
				switch {
				case errors.Is(err, store.ErrNotFound):
					probs = append(probs, fmt.Sprintf("profile %s injects %s from secret %s, which does not exist; run `icaro secret set %s --host %s`", name, prov, secret, secret, host))
				case err != nil:
					return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
				case !secrets.HostAllowed(row.Hosts, host):
					probs = append(probs, fmt.Sprintf("profile %s: secret %s is not bound to %s, so it is never sent; run `icaro secret set %s --host %s`", name, secret, host, secret, host))
				}
			}
		}
		if len(probs) > 0 {
			return doctor.Result{Severity: doctor.Warning, Detail: strings.Join(probs, "; ")}
		}
		return doctor.Result{Severity: doctor.OK, Detail: "profiles " + strings.Join(names, ", ") + " inject credentials; every secret exists and is host-bound"}
	})
}

func providerHost(provider string) string {
	// The upstreams are constants; config validation refuses unknown providers.
	u, _ := url.Parse(inject.Providers[provider].Upstream)
	return u.Hostname()
}
