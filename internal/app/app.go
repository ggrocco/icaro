// Package app composes the daemon: it builds every component from the
// configuration, owns their lifecycle, and exposes one HTTP handler and
// one list of doctor checks. Components never construct each other.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"time"

	"icaro/internal/api"
	"icaro/internal/assist"
	"icaro/internal/bots"
	"icaro/internal/computer"
	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/creds"
	"icaro/internal/crypto"
	"icaro/internal/doctor"
	"icaro/internal/githubapp"
	"icaro/internal/mcp"
	"icaro/internal/memory"
	"icaro/internal/paths"
	"icaro/internal/preview"
	"icaro/internal/secrets"
	"icaro/internal/service"
	"icaro/internal/service/botsvc"
	"icaro/internal/service/desktopsvc"
	"icaro/internal/service/sessionsvc"
	"icaro/internal/session"
	"icaro/internal/store"
	"icaro/internal/vault"
	"icaro/internal/workflow"
)

// Component is a long-running part of the daemon. Run blocks until ctx is
// cancelled; returning an error stops the daemon.
type Component interface {
	Name() string
	Run(ctx context.Context) error
}

// App is the composed daemon.
type App struct {
	Cfg     *config.Config
	Log     *slog.Logger
	Layout  paths.Layout
	Store   *store.Store
	Key     *crypto.Key
	KeyInfo secrets.KeyInfo
	Docker  *docker.Engine
	Secrets *secrets.Store
	// Sessions is the session spine (wired by internal/app/sessions.go).
	Sessions *session.Manager
	Egress   *container.DockerEgress
	Images   *container.Images
	Homes    *creds.Homes
	Service  *service.Service
	API      *api.Server
	// Previews is nil when previews.enabled is false. It implements
	// session.PreviewHook for the session manager.
	Previews *preview.Manager
	Memory   *memory.Engine
	MCP      *mcp.Server     // host MCP server at /mcp; Phase 4 adds authoring tools
	Assist   *assist.Service // the workflow assistant (ADR 0035)
	Vault    *vault.Service  // passwords and tokens for agents (ADR 0049)
	Bots     *bots.Manager   // persistent agent identities (ADR 0051)
	BotTurns *bots.Turns     // one headless CLI turn in a bot's container (ADR 0051)
	BotInbox *bots.Inbox     // bots' threads, messages and deliveries (ADR 0052)
	BotTools *bots.Tools     // bot sessions' MCP server: memory and bot tools (ADR 0052)
	// BotService is the bots' service layer, which the computers wirer
	// hands the computer manager.
	BotService *botsvc.Service
	Computers  *computer.Manager  // browser desktops for bots (ADR 0053)
	Browsers   *computer.Browsers // the browser tools' drivers (ADR 0054)
	// Desktops is the desktop viewer's service layer: the vault wirer
	// builds it, and the computers wirer hands it the computers and the
	// viewers' hub (ADR 0056).
	Desktops *desktopsvc.Service
	// SessionSvc serves the session routes and counts the attached
	// terminals an automatic update waits for; nil without sessions.
	SessionSvc *sessionsvc.Service
	// ui is the loopback UI listener, which an update handoff asks to
	// open again in the next daemon.
	ui *uiListener
	// SessionMCP is the MCP server each session kind is served, keyed by
	// kind. The wirers record a server where they hand it to the session
	// spine; a kind served none (a run session) is absent.
	SessionMCP map[string]*mcp.Server
	// Workflows holds the workflow engine and the collaborators earlier
	// wirers provide to it (see internal/app/workflows.go).
	Workflows WorkflowWiring
	// GitHubSteps grants image steps GitHub access through the relay
	// (ADR 0041); nil without the GitHub App provider.
	GitHubSteps *githubapp.Steps
	// RepoAuth authorizes the repository cache's GitHub fetches (ADR
	// 0041); nil without the GitHub App provider.
	RepoAuth *githubapp.RepoAuth

	components []Component
	checks     []doctor.Check
	closers    []func() error
}

// New builds the daemon from cfg: layout, store (migrated), secrets,
// Docker client, service layer, API and background components.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger) (*App, error) {
	a := &App{Cfg: cfg, Log: log, Layout: cfg.Layout(), SessionMCP: map[string]*mcp.Server{}}
	if err := a.Layout.Ensure(); err != nil {
		return nil, err
	}
	st, err := OpenStore(ctx, cfg)
	if err != nil {
		return nil, err
	}
	a.Store = st
	a.closers = append(a.closers, st.Close)
	if err := st.Migrate(ctx); err != nil {
		_ = a.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	// A database that holds sealed values never gets a new key: one that
	// cannot be found is out of reach, not absent.
	sealed, err := st.SealedValues(ctx)
	if err != nil {
		_ = a.Close()
		return nil, err
	}
	// The daemon cannot prompt: the fallback file needs ICARO_PASSWORD.
	key, keyInfo, err := secrets.LoadMasterKey(ctx, secrets.KeyOptions{Dir: a.Layout.Secrets(), Keyring: secrets.DefaultKeyring(nil), Create: true, Sealed: sealed})
	if err != nil {
		_ = a.Close()
		return nil, err
	}
	a.Key, a.KeyInfo = key, keyInfo
	if keyInfo.Warning != "" {
		log.Warn("master key", "warning", keyInfo.Warning)
	}

	eng, err := docker.New(cfg.Docker.Host)
	if err != nil {
		_ = a.Close()
		return nil, err
	}
	a.Docker = eng
	a.closers = append(a.closers, eng.Close)

	// The workflow engine is attached by the "workflows" wirer
	// (internal/app/workflows.go).
	a.Service = service.New(service.Options{Store: st, Key: key, LogsDir: a.Layout.Logs(), MaxTimeout: cfg.Limits.Timeout, Agents: AgentOptions(cfg), GitHubCeiling: cfg.GitHubStepPermissions(),
		MaxCallDepth: cfg.Workflows.MaxCallDepth, MaxRunsPerRoot: cfg.Workflows.MaxRunsPerRoot, PublicURL: cfg.Daemon.PublicURL, Log: log})
	a.API = api.New(a.Service, log)

	a.checks = append(a.checks, BaseChecks(cfg, st, eng, nil)...)
	for _, w := range sortedWirers() {
		if err := w.fn(ctx, a); err != nil {
			_ = a.Close()
			return nil, fmt.Errorf("wire %s: %w", w.name, err)
		}
	}
	return a, nil
}

// wirer attaches one area (sessions, previews, memory, ...) to the app.
type wirer struct {
	order int
	name  string
	fn    func(ctx context.Context, a *App) error
}

var wirers []wirer

// RegisterWirer is called from init() in internal/app/<area>.go. Lower
// order runs first: 10 secrets, 20 sessions, 30 previews, 40 memory,
// 50 integrations, 60 workflows, 70 mcp/ui.
func RegisterWirer(order int, name string, fn func(ctx context.Context, a *App) error) {
	wirers = append(wirers, wirer{order: order, name: name, fn: fn})
}

func sortedWirers() []wirer {
	out := append([]wirer(nil), wirers...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].order < out[j].order })
	return out
}

// AddCloser registers a cleanup run on Close (reverse order).
func (a *App) AddCloser(fn func() error) { a.closers = append(a.closers, fn) }

// Add registers a background component.
func (a *App) Add(c Component) { a.components = append(a.components, c) }

// AddCheck registers a doctor check.
func (a *App) AddCheck(c doctor.Check) { a.checks = append(a.checks, c) }

// Checks returns every registered doctor check.
func (a *App) Checks() []doctor.Check { return a.checks }

// Handler is the daemon's HTTP handler.
func (a *App) Handler() http.Handler { return a.API.Handler() }

// Run starts every component and waits. The first component error cancels
// the rest.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, len(a.components))
	for _, c := range a.components {
		go func(c Component) {
			err := c.Run(ctx)
			if err != nil && ctx.Err() == nil {
				err = fmt.Errorf("%s: %w", c.Name(), err)
			} else {
				err = nil
			}
			errCh <- err
		}(c)
	}
	var first error
	for range a.components {
		if err := <-errCh; err != nil && first == nil {
			first = err
			cancel()
		}
	}
	return first
}

// Close releases resources in reverse order.
func (a *App) Close() error {
	var errs []error
	for i := len(a.closers) - 1; i >= 0; i-- {
		errs = append(errs, a.closers[i]())
	}
	a.closers = nil
	return errors.Join(errs...)
}

// ConnContext marks Unix-socket connections as local (see api.ConnContext).
func ConnContext(ctx context.Context, c net.Conn) context.Context { return api.ConnContext(ctx, c) }

// OpenStore opens the configured database.
func OpenStore(ctx context.Context, cfg *config.Config) (*store.Store, error) {
	if err := cfg.Layout().Ensure(); err != nil {
		return nil, err
	}
	dsn := cfg.Database.DSN
	if cfg.Database.Driver == "sqlite" {
		dsn = cfg.SQLitePath()
	}
	return store.Open(ctx, store.Dialect(cfg.Database.Driver), dsn)
}

// dockerGated runs fn once the Docker engine answers, retrying the ping,
// so the daemon (and its API, doctor, memory) works while Docker is down.
type dockerGated struct {
	name   string
	docker interface{ Ping(context.Context) error }
	log    *slog.Logger
	run    func(context.Context) error
}

func (d *dockerGated) Name() string { return d.name }

func (d *dockerGated) Run(ctx context.Context) error {
	warned := false
	for {
		if err := d.docker.Ping(ctx); err == nil {
			return d.run(ctx)
		} else if !warned {
			d.log.Warn("docker is not reachable; waiting", "component", d.name, "err", err)
			warned = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(5 * time.Second):
		}
	}
}

// BaseChecks are the Phase 0 doctor checks. engErr is the error from
// building the Docker client, when that failed; eng must then be a nil
// interface (never a typed nil pointer) and the docker check reports it.
func BaseChecks(cfg *config.Config, st *store.Store, eng interface{ Ping(context.Context) error }, engErr error) []doctor.Check {
	l := cfg.Layout()
	checks := []doctor.Check{doctor.DaemonCheck(l), doctor.PermissionsCheck(l), doctor.HomeOwnersCheck(l), AssistantCheck(cfg), DistillCheck(cfg, st)}
	switch {
	case engErr != nil:
		checks = append(checks, doctor.Func("docker", func(context.Context) doctor.Result {
			return doctor.Result{Severity: doctor.Error, Detail: "cannot build a Docker client: " + engErr.Error() + "; check docker.host / DOCKER_HOST"}
		}))
	case eng != nil:
		checks = append(checks, doctor.Func("docker", func(ctx context.Context) doctor.Result {
			if err := eng.Ping(ctx); err != nil {
				return doctor.Result{Severity: doctor.Error, Detail: "docker is not reachable: " + err.Error() + "; " + dockerHint()}
			}
			return doctor.Result{Severity: doctor.OK, Detail: "engine reachable"}
		}))
	}
	if st != nil {
		checks = append(checks, doctor.Func("database migrations", func(ctx context.Context) doctor.Result {
			n, err := st.PendingMigrations(ctx)
			if err != nil {
				return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
			}
			if n > 0 {
				return doctor.Result{Severity: doctor.Error, Detail: fmt.Sprintf("%d pending migration(s)", n), Fix: func(ctx context.Context) (string, error) {
					return "applied migrations", st.Migrate(ctx)
				}}
			}
			return doctor.Result{Severity: doctor.OK, Detail: "up to date"}
		}))
	}
	return checks
}

func dockerHint() string {
	if _, err := os.Stat("/Applications/Docker.app"); err == nil {
		return "start Docker Desktop"
	}
	return "install Docker Engine and start it (e.g. `sudo systemctl start docker`), and make sure your user can reach the socket"
}

// CheckFactory builds doctor checks for a component from shared handles;
// used by `icaro doctor`, which runs without the daemon.
type CheckFactory func(ctx context.Context, cfg *config.Config, st *store.Store, eng *docker.Engine) []doctor.Check

// AgentOptions are the profiles agent steps may use (ADR 0037), from
// workflows.agent_profiles in config order.
func AgentOptions(cfg *config.Config) *workflow.AgentOptions {
	o := &workflow.AgentOptions{Profiles: []workflow.AgentProfile{}}
	for _, name := range cfg.Workflows.AgentProfiles {
		p := cfg.Profiles[name]
		o.Profiles = append(o.Profiles, workflow.AgentProfile{Name: name, Agent: p.Agent, Inject: len(p.Inject) > 0})
	}
	return o
}
