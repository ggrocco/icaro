package app

import (
	"context"
	"maps"
	"slices"

	"icaro/internal/computer"
	"icaro/internal/container"
	"icaro/internal/mcp"
	"icaro/internal/platform"
	"icaro/internal/preview"
	"icaro/internal/session"
)

func init() {
	// Computers (ADR 0053): a browser desktop per bot, and per coding
	// session whose profile names a computer profile, started on first
	// use, stopped when idle, at most computers.max_active at a time.
	// Each has its own internal network and an egress proxy in computer
	// mode. The bots wirer (42) has built the bot manager and its
	// service; this one hands both the computer manager, so editing,
	// pausing, archiving or removing a bot stops its computer.
	RegisterWirer(43, "computers", func(ctx context.Context, a *App) error {
		uid, gid := a.Sessions.ContainerIDs()
		co := computer.Options{
			Store: a.Store, Config: a.Cfg, Layout: a.Layout,
			Runtime: &container.DockerComputers{
				Engine: a.Docker, HelperImage: a.Cfg.Docker.HelperImage,
				Namespace: container.Namespace(a.Cfg.Home), Log: a.Log,
				PreviewNetwork: preview.Network,
			},
			PickRuntime: computerRuntimes(a.Docker),
			UID:         uid, GID: gid, Log: a.Log,
		}
		if a.Previews != nil {
			// A coding session's computer reaches its own preview, and
			// no other (ADR 0053, settled question 2).
			co.PreviewRoute = a.Previews.ComputerRoute
		}
		a.Computers = computer.New(co)
		// A coding session whose profile names a computer profile has
		// one: it stops with the session and goes when it is removed.
		a.Sessions.SetComputerHook(a.Computers)
		a.Bots.SetComputers(a.Computers, slices.Sorted(maps.Keys(a.Cfg.Computers.Profiles)))
		a.BotService.SetComputers(a.Computers)
		a.Add(&dockerGated{name: "computers", docker: a.Docker, log: a.Log, run: a.Computers.Run})
		for _, c := range ComputerChecks(ctx, a.Cfg, a.Store, a.Docker) {
			a.AddCheck(c)
		}

		// The browser tools (ADR 0054) join each bot's MCP server; a bot
		// is served them only when it has a computer.
		// Downloads are copied into, and uploads staged from, the bot's
		// or coding session's workspace, which the session manager owns.
		bo := computer.BrowserOptions{Computers: a.Computers, Store: a.Store, Workspaces: a.Sessions, Log: a.Log}
		if a.Secrets != nil {
			bo.Secrets = a.Secrets
		}
		a.Browsers = computer.NewBrowsers(bo)
		a.Add(a.Browsers)
		if srv := a.SessionMCP[session.KindBot]; srv != nil && a.BotTools != nil {
			computer.RegisterBrowserTools(srv, a.Browsers, a.BotTools)
		}
		// And the coding sessions' MCP server (agent sessions and agent
		// steps share it); a session is served them only when its
		// profile names a computer profile, and never browser_handoff.
		registered := map[*mcp.Server]bool{}
		for _, kind := range []string{session.KindAgent, session.KindStep} {
			if srv := a.SessionMCP[kind]; srv != nil && !registered[srv] {
				computer.RegisterSessionBrowserTools(srv, a.Browsers)
				registered[srv] = true
			}
		}

		// The viewers' hub (ADR 0056): who watches each desktop, and the
		// one viewer connection that may drive it. Ending a lease makes
		// the agent's element references stale, a hand-back wakes the
		// bot, and both ends are audited with the desktop's opens.
		vo := computer.ViewerOptions{Store: a.Store, Invalidate: a.Browsers.Invalidate, Timeout: a.Cfg.Computers.HandoffTimeout,
			Log: a.Log.With("component", "viewers")}
		if a.BotInbox != nil {
			vo.Poke = a.BotInbox.Poke
		}
		if a.Desktops != nil {
			vo.Audit = a.Desktops.AuditLease
		}
		viewers := computer.NewViewers(vo)
		a.Add(viewers)
		if a.Desktops != nil {
			a.Desktops.SetLeases(viewers)
			a.Desktops.SetComputers(a.Bots, a.Computers)
		}
		return nil
	})
}

// computerRuntimes picks a computer profile's runtime on eng's host
// (container.ComputerRuntime); runc is a default only on Docker Desktop.
func computerRuntimes(eng container.RuntimeEngine) func(context.Context, string) (string, error) {
	return func(ctx context.Context, configured string) (string, error) {
		return container.ComputerRuntime(ctx, eng, configured, platform.IsMacOS())
	}
}
