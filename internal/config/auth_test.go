package config

import (
	"strings"
	"testing"
)

func TestAuthDefaults(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.Mode != AuthToken || cfg.Auth.Accounts() || cfg.Auth.RPID != "localhost" || cfg.Auth.RPName != "Ícaro" {
		t.Fatalf("defaults: %+v", cfg.Auth)
	}
	if o := cfg.AuthOrigins(); len(o) != 1 || o[0] != "http://localhost:8787" {
		t.Fatalf("origins: %v", o)
	}
	cfg.Daemon.UIListen = ""
	if o := cfg.AuthOrigins(); o[0] != "http://localhost" {
		t.Fatalf("origins without a listener: %v", o)
	}
	cfg.Auth.Origins = []string{"https://icaro.example.com"}
	if o := cfg.AuthOrigins(); o[0] != "https://icaro.example.com" {
		t.Fatal(o)
	}
}

func TestAuthValidate(t *testing.T) {
	ok := []AuthConfig{
		{},
		{Mode: AuthToken, RPID: "anything at all"},
		{Mode: AuthAccounts, RPID: "localhost"},
		{Mode: AuthAccounts, RPID: "localhost", Origins: []string{"http://localhost:8787", "http://icaro.localhost:8787"}},
		{Mode: AuthAccounts, RPID: "example.com", Origins: []string{"https://icaro.example.com", "https://example.com/"}},
	}
	for _, a := range ok {
		if errs := a.validate(); len(errs) != 0 {
			t.Fatalf("%+v: %v", a, errs)
		}
	}
	bad := map[string]AuthConfig{
		"must be token or accounts":  {Mode: "oidc"},
		"lowercase domain name":      {Mode: AuthAccounts, RPID: "127.0.0.1"},
		"not an IP":                  {Mode: AuthAccounts, RPID: ""},
		"bind to an IP":              {Mode: AuthAccounts, RPID: "Example.com"},
		"must be https":              {Mode: AuthAccounts, RPID: "example.com", Origins: []string{"http://example.com"}},
		"must be http(s)":            {Mode: AuthAccounts, RPID: "example.com", Origins: []string{"ftp://example.com"}},
		"or a subdomain":             {Mode: AuthAccounts, RPID: "example.com", Origins: []string{"https://evil-example.com"}},
		"must be a scheme and host":  {Mode: AuthAccounts, RPID: "example.com", Origins: []string{"https://example.com/path"}},
		"a scheme and host, like":    {Mode: AuthAccounts, RPID: "example.com", Origins: []string{"example.com"}},
		"scheme and host, like http": {Mode: AuthAccounts, RPID: "example.com", Origins: []string{"https://u@example.com"}},
	}
	for want, a := range bad {
		errs := a.validate()
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), want) {
			t.Fatalf("%q: %v", want, errs)
		}
	}
	isolate(t)
	cfg, _ := Load("")
	cfg.Auth.Mode = "nope"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "auth.mode") {
		t.Fatal(err)
	}
}

func TestOIDCValidate(t *testing.T) {
	okta := OIDCProvider{Name: "okta", Issuer: "https://acme.okta.com/oauth2/default", ClientID: "0oa1", ClientSecret: "okta-secret"}
	acc := func(ps ...OIDCProvider) AuthConfig {
		return AuthConfig{Mode: AuthAccounts, RPID: "localhost", OIDC: ps}
	}
	local := OIDCProvider{Name: "dev-idp", Issuer: "http://127.0.0.1:9000", ClientID: "c", Scopes: []string{"openid"}}
	if errs := acc(okta, local, OIDCProvider{Name: "kc", Issuer: "http://localhost:8080/realms/x", ClientID: "c"}).validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
	if p, ok := acc(okta, local).OIDCProvider("dev-idp"); !ok || p.ClientID != "c" {
		t.Fatal(p, ok)
	}
	if _, ok := acc(okta).OIDCProvider("nope"); ok {
		t.Fatal("found a missing provider")
	}
	with := func(f func(*OIDCProvider)) OIDCProvider { p := okta; f(&p); return p }
	for want, a := range map[string]AuthConfig{
		"needs auth.mode: accounts": {OIDC: []OIDCProvider{okta}},
		".name \"Okta\" must match": acc(with(func(p *OIDCProvider) { p.Name = "Okta" })),
		"used twice":                acc(okta, okta),
		"must be https":             acc(with(func(p *OIDCProvider) { p.Issuer = "http://acme.okta.com" })),
		"without a query":           acc(with(func(p *OIDCProvider) { p.Issuer = "https://acme.okta.com?x=1" })),
		"absolute URL":              acc(with(func(p *OIDCProvider) { p.Issuer = "acme.okta.com" })),
		"client_id is required":     acc(with(func(p *OIDCProvider) { p.ClientID = "" })),
		"is not a secret name":      acc(with(func(p *OIDCProvider) { p.ClientSecret = "has space" })),
		"must include openid":       acc(with(func(p *OIDCProvider) { p.Scopes = []string{"email"} })),
	} {
		errs := a.validate()
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), want) {
			t.Errorf("%q: %v", want, errs)
		}
	}
}
