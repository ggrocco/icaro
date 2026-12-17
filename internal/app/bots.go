package app

import (
	"context"
	"path/filepath"

	"icaro/internal/api"
	"icaro/internal/bots"
	"icaro/internal/mcp"
	"icaro/internal/memory"
	"icaro/internal/service/botsvc"
	"icaro/internal/session"
)

func init() {
	// Bots (ADR 0051): persistent agent identities, managed only by
	// people over the API. They run under the profiles in bots.profiles;
	// with none listed, every create is refused and bots are off. Each
	// bot runs in one session of the spine (ADR 0052), which stops its
	// container on a profile change or archive and removes its files.
	// The inbox (ADR 0052) delivers people's messages to them, a turn per
	// thread at a time, and runs as a component. Memory (40) is wired
	// before this, for the bots' own MCP server.
	RegisterWirer(42, "bots", func(_ context.Context, a *App) error {
		a.Bots = bots.New(a.Store, a.Cfg.Bots.Profiles)
		var inbox botsvc.Inbox
		if a.Sessions != nil {
			a.Bots.SetSessions(a.Sessions)
			// Turns run in the bot's session; the inbox (ADR 0052) starts them.
			o := bots.TurnOptions{
				Store: a.Store, Sessions: a.Sessions, Config: a.Cfg, Log: a.Log,
				LogsDir: filepath.Join(a.Layout.Logs(), "bots"),
			}
			if a.Secrets != nil {
				o.Secrets = a.Secrets
			}
			a.BotTurns = bots.NewTurns(o)
			io := bots.InboxOptions{Store: a.Store, Turns: a.BotTurns, Sessions: a.Sessions, Config: a.Cfg, Log: a.Log}
			if a.Secrets != nil {
				io.Secrets = a.Secrets
			}
			a.BotInbox = bots.NewInbox(io)
			a.Bots.SetInbox(a.BotInbox)
			a.Add(a.BotInbox)
			inbox = a.BotInbox
			// Each bot session gets its own MCP server (ADR 0052): its
			// memory in the scope bot:<id> and the bot tools, and nothing
			// of a coding session's (no vault or authoring tools).
			srv := mcp.NewServer("icaro-bot", buildVersion(), bots.BotInstructions)
			if a.Memory != nil {
				memory.RegisterTools(srv, a.Memory)
			}
			a.BotTools = bots.NewTools(srv, a.BotInbox, a.Store, a.Sessions)
			a.Sessions.SetBotAttacher(a.BotTools)
			a.SessionMCP[session.KindBot] = srv
		}
		a.BotService = botsvc.New(a.Bots, inbox)
		api.RegisterBots(a.API, a.BotService)
		for _, c := range BotChecks(context.Background(), a.Cfg, a.Store, a.Docker) {
			a.AddCheck(c)
		}
		return nil
	})
}
