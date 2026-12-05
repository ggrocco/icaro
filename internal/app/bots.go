package app

import (
	"context"
	"path/filepath"

	"icaro/internal/api"
	"icaro/internal/bots"
	"icaro/internal/service/botsvc"
)

func init() {
	// Bots (ADR 0051): persistent agent identities, managed only by
	// people over the API. They run under the profiles in bots.profiles;
	// with none listed, every create is refused and bots are off. Each
	// bot runs in one session of the spine (ADR 0052), which stops its
	// container on a profile change or archive and removes its files.
	RegisterWirer(42, "bots", func(_ context.Context, a *App) error {
		a.Bots = bots.New(a.Store, a.Cfg.Bots.Profiles)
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
		}
		api.RegisterBots(a.API, botsvc.New(a.Bots))
		return nil
	})
}
