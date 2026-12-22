package app

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"icaro/internal/accounts"
	"icaro/internal/api"
	"icaro/internal/config"
	"icaro/internal/oidc"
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
			RP:        webauthn.RP{ID: a.Cfg.Auth.RPID, Name: a.Cfg.Auth.RPName, Origins: origins},
			Providers: providers(a, origins[0]),
		})
		if err := m.Prepare(ctx); err != nil {
			return err
		}
		if a.Cfg.Daemon.UITrustLoopback {
			a.Log.Warn("auth.mode is accounts but daemon.ui_trust_loopback is on: the loopback UI listener still needs no sign-in")
		}
		a.Log.Info("accounts mode: the web UI signs in user accounts", "rp_id", a.Cfg.Auth.RPID, "origins", origins, "oidc_providers", len(a.Cfg.Auth.OIDC))
		api.RegisterAccounts(a.API, accountsvc.New(m, origins[0]))
		return nil
	})
}

// oidcTimeout bounds every request to an OpenID provider.
const oidcTimeout = 15 * time.Second

// providers builds the OpenID providers of auth.oidc (ADR 0064). The
// client secret is an Ícaro secret scoped to the issuer's host, read at
// each sign-in so a rotated secret needs no restart. Requests to the
// provider are the daemon's own, to an issuer an admin configured: they
// do not go through the integration SSRF guard.
func providers(a *App, base string) []accounts.Provider {
	out := make([]accounts.Provider, 0, len(a.Cfg.Auth.OIDC))
	hc := &http.Client{Timeout: oidcTimeout}
	for _, p := range a.Cfg.Auth.OIDC {
		out = append(out, accounts.Provider{
			Name: p.Name, Label: p.Label, MFA: p.MFA,
			Client: oidc.Provider{Issuer: p.Issuer, ClientID: p.ClientID, Scopes: p.Scopes, HTTP: hc,
				RedirectURL: accountsvc.CallbackURL(base, p.Name)},
			Secret: clientSecret(a, p),
		})
	}
	return out
}

func clientSecret(a *App, p config.OIDCProvider) func(context.Context) (string, error) {
	if p.ClientSecret == "" {
		return nil // a public client: PKCE alone
	}
	host := ""
	if u, err := url.Parse(p.Issuer); err == nil { // validated by config
		host = u.Hostname()
	}
	return func(ctx context.Context) (string, error) { return a.Secrets.ResolveFor(ctx, p.ClientSecret, host) }
}
