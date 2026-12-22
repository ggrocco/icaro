// Package accountsvc is the service layer of user accounts and strong
// sign-in (ADR 0062, ADR 0045): it holds the request rules of the
// /api/v1/auth, /api/v1/account and /api/v1/users routes and maps the
// accounts errors to the service's.
package accountsvc

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"icaro/internal/accounts"
	"icaro/internal/service"
	"icaro/internal/webauthn"
)

// The types the account routes serve.
type (
	User                 = accounts.User
	NewUser              = accounts.NewUser
	Update               = accounts.Update
	Account              = accounts.Account
	Passkey              = accounts.Passkey
	Principal            = accounts.Principal
	EnrollStart          = accounts.EnrollStart
	EnrollFinish         = accounts.EnrollFinish
	PasskeyStart         = accounts.PasskeyStart
	PasskeyCreate        = accounts.PasskeyCreate
	TOTPStart            = accounts.TOTPStart
	ProviderInfo         = accounts.ProviderInfo
	Identity             = accounts.Identity
	OIDCStart            = accounts.OIDCStart
	OIDCCallback         = accounts.OIDCCallback
	OIDCResult           = accounts.OIDCResult
	RegistrationResponse = webauthn.RegistrationResponse
	AssertionResponse    = webauthn.AssertionResponse
)

// Manager is what the service needs of accounts.Manager.
type Manager interface {
	Create(ctx context.Context, in NewUser) (*User, string, error)
	List(ctx context.Context) ([]User, error)
	Get(ctx context.Context, name string) (*User, error)
	Update(ctx context.Context, name string, in Update) (*User, error)
	Disable(ctx context.Context, name string) (*User, error)
	Enable(ctx context.Context, name string) (*User, error)
	Reset(ctx context.Context, name string) (*User, string, error)
	Delete(ctx context.Context, name string) error
	LoginCode(ctx context.Context, name string) (string, error)

	EnrollBegin(ctx context.Context, code string) (*EnrollStart, error)
	EnrollFinish(ctx context.Context, in EnrollFinish) (*accounts.Enrolled, error)
	PasskeyBegin(ctx context.Context) (*PasskeyStart, error)
	PasskeyFinish(ctx context.Context, flow string, resp *AssertionResponse) (string, *Principal, error)
	Fallback(ctx context.Context, name, code, totp string) (string, *Principal, error)

	Account(ctx context.Context, cookie string) (*Account, error)
	AddPasskeyBegin(ctx context.Context, cookie string) (*PasskeyCreate, error)
	AddPasskeyFinish(ctx context.Context, cookie, flow, name string, resp *RegistrationResponse) (*Passkey, error)
	RemovePasskey(ctx context.Context, cookie, id string) error
	TOTPBegin(ctx context.Context, cookie string) (*TOTPStart, error)
	TOTPFinish(ctx context.Context, cookie, flow, code string) error
	RegenerateRecovery(ctx context.Context, cookie string) ([]string, error)

	Providers() []ProviderInfo
	Link(ctx context.Context, name, provider, email string) (*User, error)
	Unlink(ctx context.Context, name, provider string) (*User, error)
	OIDCBegin(ctx context.Context, provider string) (*OIDCStart, error)
	OIDCFinish(ctx context.Context, cb OIDCCallback) (*OIDCResult, error)
	StepUpBegin(ctx context.Context, token string) (*PasskeyStart, error)
	StepUpFinish(ctx context.Context, flow string, resp *AssertionResponse) (string, *Principal, error)
}

// Service serves accounts.
type Service struct {
	m Manager
	// base is the UI origin enrollment and login links point at.
	base string
}

// New returns the service over m. base is the origin the browser uses
// (the first of auth.origins).
func New(m Manager, base string) *Service {
	return &Service{m: m, base: strings.TrimRight(base, "/")}
}

// Created is a new (or reset) user with their single-use enrollment link.
// The code is in the URL fragment, so it reaches no server log.
type Created struct {
	User       *User  `json:"user"`
	EnrollCode string `json:"enroll_code"`
	EnrollURL  string `json:"enroll_url"`
	ExpiresIn  int    `json:"expires_in_seconds"`
}

// Session is a signed-in browser session: the cookie value (set by the
// API, never written to a body) and who it is.
type Session struct {
	Cookie        string
	Principal     *Principal
	RecoveryCodes []string
}

// LinkURL is the UI link for a fragment route, e.g. "signin/<code>".
func (s *Service) LinkURL(route string) string {
	return s.base + "/ui/#/" + route
}

// Base is the UI origin.
func (s *Service) Base() string { return s.base }

func (s *Service) created(u *User, code string, err error) (*Created, error) {
	if err != nil {
		return nil, mapErr(err)
	}
	return &Created{User: u, EnrollCode: code, EnrollURL: s.LinkURL("enroll/" + url.PathEscape(code)), ExpiresIn: int(accounts.EnrollTTL.Seconds())}, nil
}

// --- administration (admin scope) ---

// Create adds a user.
func (s *Service) Create(ctx context.Context, in NewUser) (*Created, error) {
	return s.created(s.m.Create(ctx, in))
}

// List lists users.
func (s *Service) List(ctx context.Context) ([]User, error) {
	us, err := s.m.List(ctx)
	if us == nil {
		us = []User{}
	}
	return us, mapErr(err)
}

// Get returns a user.
func (s *Service) Get(ctx context.Context, name string) (*User, error) {
	return wrap(s.m.Get(ctx, name))
}

// Update changes a user's scope or display name.
func (s *Service) Update(ctx context.Context, name string, in Update) (*User, error) {
	return wrap(s.m.Update(ctx, name, in))
}

// Disable disables a user.
func (s *Service) Disable(ctx context.Context, name string) (*User, error) {
	return wrap(s.m.Disable(ctx, name))
}

// Enable enables a user.
func (s *Service) Enable(ctx context.Context, name string) (*User, error) {
	return wrap(s.m.Enable(ctx, name))
}

// Reset removes a user's factors and returns a new enrollment link.
func (s *Service) Reset(ctx context.Context, name string) (*Created, error) {
	return s.created(s.m.Reset(ctx, name))
}

// Delete removes a user.
func (s *Service) Delete(ctx context.Context, name string) error {
	return mapErr(s.m.Delete(ctx, name))
}

// LoginLink mints a fallback login code for a user and returns its link.
// Only the socket may call it (the API enforces that).
func (s *Service) LoginLink(ctx context.Context, name string) (string, error) {
	code, err := s.m.LoginCode(ctx, name)
	if err != nil {
		return "", mapErr(err)
	}
	return s.LinkURL("signin/" + url.PathEscape(code)), nil
}

// --- sign-in (no authentication) ---

// EnrollBegin starts enrollment.
func (s *Service) EnrollBegin(ctx context.Context, code string) (*EnrollStart, error) {
	if strings.TrimSpace(code) == "" {
		return nil, &service.BadRequest{Msg: "code is required"}
	}
	return wrap(s.m.EnrollBegin(ctx, code))
}

// EnrollFinish finishes enrollment and signs the user in.
func (s *Service) EnrollFinish(ctx context.Context, in EnrollFinish) (*Session, error) {
	e, err := s.m.EnrollFinish(ctx, in)
	if err != nil {
		return nil, mapErr(err)
	}
	p := e.Principal
	return &Session{Cookie: e.Cookie, Principal: &p, RecoveryCodes: e.RecoveryCodes}, nil
}

// PasskeyBegin starts a passkey sign-in.
func (s *Service) PasskeyBegin(ctx context.Context) (*PasskeyStart, error) {
	return wrap(s.m.PasskeyBegin(ctx))
}

// PasskeyFinish finishes a passkey sign-in.
func (s *Service) PasskeyFinish(ctx context.Context, flow string, resp *AssertionResponse) (*Session, error) {
	c, p, err := s.m.PasskeyFinish(ctx, flow, resp)
	if err != nil {
		return nil, mapErr(err)
	}
	return &Session{Cookie: c, Principal: p}, nil
}

// Fallback signs in with a one-time code plus TOTP.
func (s *Service) Fallback(ctx context.Context, name, code, totp string) (*Session, error) {
	if name == "" || code == "" || totp == "" {
		return nil, &service.BadRequest{Msg: "name, code and totp are required"}
	}
	c, p, err := s.m.Fallback(ctx, name, code, totp)
	if err != nil {
		return nil, mapErr(err)
	}
	return &Session{Cookie: c, Principal: p}, nil
}

// --- the signed-in user (cookie) ---

// Account returns the user's own view.
func (s *Service) Account(ctx context.Context, cookie string) (*Account, error) {
	return wrap(s.m.Account(ctx, cookie))
}

// AddPasskeyBegin starts adding a passkey.
func (s *Service) AddPasskeyBegin(ctx context.Context, cookie string) (*PasskeyCreate, error) {
	return wrap(s.m.AddPasskeyBegin(ctx, cookie))
}

// AddPasskeyFinish stores the new passkey.
func (s *Service) AddPasskeyFinish(ctx context.Context, cookie, flow, name string, resp *RegistrationResponse) (*Passkey, error) {
	return wrap(s.m.AddPasskeyFinish(ctx, cookie, flow, name, resp))
}

// RemovePasskey removes a passkey.
func (s *Service) RemovePasskey(ctx context.Context, cookie, id string) error {
	return mapErr(s.m.RemovePasskey(ctx, cookie, id))
}

// TOTPBegin starts replacing the TOTP authenticator.
func (s *Service) TOTPBegin(ctx context.Context, cookie string) (*TOTPStart, error) {
	return wrap(s.m.TOTPBegin(ctx, cookie))
}

// TOTPFinish confirms the new TOTP authenticator.
func (s *Service) TOTPFinish(ctx context.Context, cookie, flow, code string) error {
	return mapErr(s.m.TOTPFinish(ctx, cookie, flow, code))
}

// RegenerateRecovery replaces the recovery codes.
func (s *Service) RegenerateRecovery(ctx context.Context, cookie string) ([]string, error) {
	return wrap(s.m.RegenerateRecovery(ctx, cookie))
}

func wrap[T any](v T, err error) (T, error) { return v, mapErr(err) }

// mapErr maps accounts errors. Every failed sign-in is the same 401.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, accounts.ErrProvider):
		return &service.Upstream{Msg: "the identity provider is unavailable; try again, or sign in with a passkey"}
	case errors.Is(err, accounts.ErrSignIn):
		return fmt.Errorf("%w: sign-in failed", service.ErrUnauthorized)
	case errors.Is(err, accounts.ErrUnauthorized):
		return fmt.Errorf("%w: sign in with a user account", service.ErrUnauthorized)
	case errors.Is(err, accounts.ErrStale):
		return fmt.Errorf("%w: %s", service.ErrForbidden, err.Error())
	case errors.Is(err, accounts.ErrNotFound):
		return fmt.Errorf("%w: %s", service.ErrNotFound, err.Error())
	case errors.Is(err, accounts.ErrConflict):
		return &service.Conflict{Msg: err.Error()}
	case errors.Is(err, accounts.ErrLastPasskey):
		return &service.Conflict{Msg: "the last passkey cannot be removed; add another first"}
	case errors.Is(err, accounts.ErrInvalid):
		return &service.BadRequest{Msg: strings.TrimPrefix(err.Error(), "accounts: invalid: ")}
	}
	return err
}

// --- OpenID providers (ADR 0064) ---

// OIDCFlowTTL bounds a sign-in at a provider; the binding cookie lives
// as long.
const OIDCFlowTTL = accounts.OIDCFlowTTL

// CallbackURL is where provider sends the browser back: the redirect URI
// to register with it.
func CallbackURL(base, provider string) string {
	return strings.TrimRight(base, "/") + "/api/v1/auth/oidc/" + url.PathEscape(provider) + "/callback"
}

// Providers lists the providers the sign-in page offers.
func (s *Service) Providers() []ProviderInfo { return s.m.Providers() }

// Link links a user to an identity at a provider.
func (s *Service) Link(ctx context.Context, name, provider, email string) (*User, error) {
	if provider == "" || email == "" {
		return nil, &service.BadRequest{Msg: "provider and email are required"}
	}
	return wrap(s.m.Link(ctx, name, provider, email))
}

// Unlink removes a user's link to a provider.
func (s *Service) Unlink(ctx context.Context, name, provider string) (*User, error) {
	return wrap(s.m.Unlink(ctx, name, provider))
}

// OIDCBegin starts a sign-in at a provider.
func (s *Service) OIDCBegin(ctx context.Context, provider string) (*OIDCStart, error) {
	return wrap(s.m.OIDCBegin(ctx, provider))
}

// OIDCFinish handles the provider's callback. It always returns where to
// send the browser: the UI, the passkey step-up page, or the sign-in page
// with why it failed. The session is set when sess is not nil.
func (s *Service) OIDCFinish(ctx context.Context, cb OIDCCallback) (redirect string, sess *Session) {
	r, err := s.m.OIDCFinish(ctx, cb)
	switch {
	case errors.Is(err, accounts.ErrProvider):
		return s.LinkURL("oidc/unavailable"), nil
	case err != nil:
		return s.LinkURL("oidc/failed"), nil
	case r.StepUp != "":
		return s.LinkURL("oidc/stepup/" + url.PathEscape(r.StepUp)), nil
	}
	return s.base + "/ui/#/", &Session{Cookie: r.Cookie, Principal: r.Principal}
}

// StepUpBegin starts the passkey step-up of a provider sign-in.
func (s *Service) StepUpBegin(ctx context.Context, token string) (*PasskeyStart, error) {
	if strings.TrimSpace(token) == "" {
		return nil, &service.BadRequest{Msg: "token is required"}
	}
	return wrap(s.m.StepUpBegin(ctx, token))
}

// StepUpFinish finishes the step-up and signs the user in.
func (s *Service) StepUpFinish(ctx context.Context, flow string, resp *AssertionResponse) (*Session, error) {
	c, p, err := s.m.StepUpFinish(ctx, flow, resp)
	if err != nil {
		return nil, mapErr(err)
	}
	return &Session{Cookie: c, Principal: p}, nil
}
