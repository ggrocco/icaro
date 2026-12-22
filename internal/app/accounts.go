package app

import (
	"context"

	"icaro/internal/accounts"
	"icaro/internal/api"
	"icaro/internal/service/accountsvc"
	"icaro/internal/webauthn"
)

func init() {
	// User accounts and strong sign-in (ADR 0062), only under auth.mode
	// accounts. Wired before the UI so its routes know the mode.
	RegisterWirer(74, "accounts", func(ctx context.Context, a *App) error {
		if !a.Cfg.Auth.Accounts() {
			return nil
		}
		origins := a.Cfg.AuthOrigins()
		m := accounts.New(accounts.Options{
			Store: a.Store, Key: a.Key, Log: a.Log,
			RP: webauthn.RP{ID: a.Cfg.Auth.RPID, Name: a.Cfg.Auth.RPName, Origins: origins},
		})
		if err := m.Prepare(ctx); err != nil {
			return err
		}
		if a.Cfg.Daemon.UITrustLoopback {
			a.Log.Warn("auth.mode is accounts but daemon.ui_trust_loopback is on: the loopback UI listener still needs no sign-in")
		}
		a.Log.Info("accounts mode: the web UI signs in user accounts", "rp_id", a.Cfg.Auth.RPID, "origins", origins)
		api.RegisterAccounts(a.API, accountsvc.New(m, origins[0]))
		return nil
	})
}
