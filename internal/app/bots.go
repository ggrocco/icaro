package app

import (
	"context"

	"icaro/internal/api"
	"icaro/internal/bots"
	"icaro/internal/service/botsvc"
)

func init() {
	// Bots (ADR 0051): persistent agent identities, managed only by
	// people over the API. They run under the profiles in bots.profiles;
	// with none listed, every create is refused and bots are off.
	RegisterWirer(42, "bots", func(_ context.Context, a *App) error {
		a.Bots = bots.New(a.Store, a.Cfg.Bots.Profiles)
		api.RegisterBots(a.API, botsvc.New(a.Bots))
		return nil
	})
}
