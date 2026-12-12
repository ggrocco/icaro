package app

import (
	"context"
	"maps"
	"slices"

	"icaro/internal/computer"
	"icaro/internal/container"
	"icaro/internal/platform"
)

func init() {
	// Computers (ADR 0053): a browser desktop per bot, started on first
	// use, stopped when idle, at most computers.max_active at a time.
	// Each has its own internal network and an egress proxy in computer
	// mode. The bots wirer (42) has built the bot manager and its
	// service; this one hands both the computer manager, so editing,
	// pausing, archiving or removing a bot stops its computer.
	RegisterWirer(43, "computers", func(_ context.Context, a *App) error {
		uid, gid := a.Sessions.ContainerIDs()
		a.Computers = computer.New(computer.Options{
			Store: a.Store, Config: a.Cfg, Layout: a.Layout,
			Runtime: &container.DockerComputers{
				Engine: a.Docker, HelperImage: a.Cfg.Docker.HelperImage,
				Namespace: container.Namespace(a.Cfg.Home), Log: a.Log,
			},
			PickRuntime: computerRuntimes(a.Docker),
			UID:         uid, GID: gid, Log: a.Log,
		})
		a.Bots.SetComputers(a.Computers, slices.Sorted(maps.Keys(a.Cfg.Computers.Profiles)))
		a.BotService.SetComputers(a.Computers)
		a.Add(&dockerGated{name: "computers", docker: a.Docker, log: a.Log, run: a.Computers.Run})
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
