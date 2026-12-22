package accounts

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/oidc"
	"icaro/internal/store"
	"icaro/internal/webauthn"
)

// OIDCFlowTTL bounds a sign-in at an OpenID provider: the person may have
// to type a password and approve a push there.
const OIDCFlowTTL = 10 * time.Minute

// Flow kinds of an OpenID sign-in (ADR 0064).
const (
	flowOIDC       = "oidc"         // the authorization request; its token is the state
	flowStepUp     = "oidc-stepup"  // a verified ID token waiting for a passkey
	flowStepUpAuth = "oidc-stepup2" // the passkey assertion of a step-up
)

// MethodOIDC is the session method of a sign-in at provider; a step-up
// adds "+passkey".
func MethodOIDC(provider string, stepUp bool) string {
	if stepUp {
		return "oidc:" + provider + "+passkey"
	}
	return "oidc:" + provider
}

// ErrProvider is an OpenID provider that could not be reached or answered
// with an error of its own.
var ErrProvider = errors.New("accounts: the identity provider is unavailable")

// Provider is an OpenID provider accounts may sign in with.
type Provider struct {
	Name  string
	Label string
	// Client is the provider and this daemon's registration, without the
	// client secret.
	Client oidc.Provider
	// Secret returns the client secret at each sign-in, so a changed
	// secret needs no restart; nil is a public client.
	Secret func(context.Context) (string, error)
	// MFA are the amr values that count as multi-factor; empty is
	// oidc.MFAMethods.
	MFA []string
}

// ProviderInfo is what the sign-in page shows of a provider.
type ProviderInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// Identity is a user's link to a provider as the API serves it.
type Identity struct {
	Provider string `json:"provider"`
	Email    string `json:"email"`
	// Bound is set once a sign-in there bound the provider's subject.
	Bound      bool       `json:"bound"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// Providers lists the configured providers by name.
func (m *Manager) Providers() []ProviderInfo {
	out := make([]ProviderInfo, 0, len(m.providers))
	for _, p := range m.providers {
		label := p.Label
		if label == "" {
			label = p.Name
		}
		out = append(out, ProviderInfo{Name: p.Name, Label: label})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) provider(name string) (*Provider, error) {
	p, ok := m.providers[name]
	if !ok {
		return nil, fmt.Errorf("%w: identity provider %q", ErrNotFound, name)
	}
	return p, nil
}

// client is the provider's client with its secret resolved now.
func (m *Manager) client(ctx context.Context, p *Provider) (*oidc.Provider, error) {
	c := p.Client
	if p.Secret != nil {
		s, err := p.Secret(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: the client secret of %s: %v", ErrProvider, p.Name, err)
		}
		c.ClientSecret = s
	}
	return &c, nil
}

// --- administration ---

func normEmail(e string) (string, error) {
	e = strings.ToLower(strings.TrimSpace(e))
	at := strings.IndexByte(e, '@')
	if len(e) > 254 || at < 1 || at == len(e)-1 || strings.ContainsAny(e, " \t\r\n") {
		return "", invalid("%q is not an email address", e)
	}
	return e, nil
}

// Link links a user to an identity at provider: the first sign-in there
// whose ID token carries email, verified, binds that identity.
func (m *Manager) Link(ctx context.Context, name, provider, email string) (*User, error) {
	if _, err := m.provider(provider); err != nil {
		return nil, invalid("no identity provider %q in auth.oidc", provider)
	}
	e, err := normEmail(email)
	if err != nil {
		return nil, err
	}
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := m.st.LinkIdentity(ctx, &store.IdentityRow{ID: randomToken("idn_"), UserID: u.ID, Provider: provider, Email: e}); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: %s is already linked at %s, or %s is another user's", ErrConflict, name, provider, e)
		}
		return nil, err
	}
	m.log.Info("identity linked", "user", name, "provider", provider, "email", e)
	return m.Get(ctx, name)
}

// Unlink removes a user's link to provider and ends the sessions it opened.
func (m *Manager) Unlink(ctx context.Context, name, provider string) (*User, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := m.st.UnlinkIdentity(ctx, u.ID, provider); err != nil {
		return nil, mapStore(err)
	}
	m.log.Info("identity unlinked", "user", name, "provider", provider)
	return m.Get(ctx, name)
}

func (m *Manager) identities(ctx context.Context, userID string) ([]Identity, error) {
	rows, err := m.st.ListIdentities(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]Identity, 0, len(rows))
	for _, r := range rows {
		out = append(out, Identity{Provider: r.Provider, Email: r.Email, Bound: r.Subject != "", LastUsedAt: r.LastUsedAt})
	}
	return out, nil
}

// --- sign-in ---

// OIDCStart is where to send the browser, and the value to bind this
// sign-in to it (a cookie the callback must bring back).
type OIDCStart struct {
	URL     string
	Binding string
}

type oidcFlow struct {
	Provider string `json:"provider"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Binding  string `json:"binding"` // SHA-256 of the browser's binding
}

// OIDCBegin starts a sign-in at provider.
func (m *Manager) OIDCBegin(ctx context.Context, provider string) (*OIDCStart, error) {
	p, err := m.provider(provider)
	if err != nil {
		return nil, err
	}
	c, err := m.client(ctx, p)
	if err != nil {
		return nil, err
	}
	md, err := c.Discover(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrProvider, provider, err)
	}
	_ = m.st.PurgeAuth(ctx)
	state, binding := randomToken("ics_"), randomToken("")
	f := oidcFlow{Provider: provider, Nonce: randomToken(""), Verifier: randomToken(""), Binding: crypto.HashToken(binding)}
	data, _ := json.Marshal(f) // plain strings: never fails
	if err := m.st.CreateAuthFlow(ctx, &store.AuthFlowRow{ID: crypto.HashToken(state), Kind: flowOIDC, Challenge: []byte{0},
		Data: data, ExpiresAt: m.now().Add(OIDCFlowTTL)}); err != nil {
		return nil, err
	}
	return &OIDCStart{URL: c.AuthURL(md, state, f.Nonce, f.Verifier), Binding: binding}, nil
}

// OIDCCallback is the provider's answer to OIDCBegin.
type OIDCCallback struct {
	Provider string
	State    string
	Code     string
	// Error is the provider's error parameter, when it refused.
	Error   string
	Binding string
}

// OIDCResult is a finished sign-in, or one that needs the account's
// passkey too: then StepUp is the token for StepUpBegin and nothing else
// is set.
type OIDCResult struct {
	Cookie    string
	Principal *Principal
	StepUp    string
}

// OIDCFinish checks the provider's answer, and signs the linked account in
// when the provider reports multi-factor sign-in; otherwise it asks for a
// passkey step-up.
func (m *Manager) OIDCFinish(ctx context.Context, cb OIDCCallback) (*OIDCResult, error) {
	fr, err := m.st.ConsumeAuthFlow(ctx, crypto.HashToken(cb.State), flowOIDC)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, m.fail(ctx, nil, "oidc: unknown, used or expired state")
		}
		return nil, err
	}
	var f oidcFlow
	_ = json.Unmarshal(fr.Data, &f) // written by OIDCBegin
	switch {
	case f.Provider != cb.Provider:
		return nil, m.fail(ctx, nil, "oidc: the state belongs to another provider")
	case subtle.ConstantTimeCompare([]byte(f.Binding), []byte(crypto.HashToken(cb.Binding))) != 1:
		return nil, m.fail(ctx, nil, "oidc: the callback came to another browser than the one that started the sign-in")
	case cb.Error != "":
		return nil, m.fail(ctx, nil, "oidc: the provider refused: "+cb.Error)
	}
	p, err := m.provider(cb.Provider)
	if err != nil {
		return nil, err
	}
	c, err := m.client(ctx, p)
	if err != nil {
		return nil, err
	}
	claims, err := m.verify(ctx, c, cb.Code, f)
	if err != nil {
		return nil, err
	}
	email := ""
	if claims.EmailVerified {
		email = strings.ToLower(claims.Email)
	}
	id, err := m.st.FindIdentity(ctx, cb.Provider, claims.Subject, email)
	if errors.Is(err, store.ErrNotFound) {
		return nil, m.fail(ctx, nil, fmt.Sprintf("oidc: no account is linked to %s subject %s (email %q, verified %v)", cb.Provider, claims.Subject, claims.Email, bool(claims.EmailVerified)))
	}
	if err != nil {
		return nil, err
	}
	u, err := m.st.GetUserByID(ctx, id.UserID)
	if err != nil {
		return nil, err
	}
	if !m.usable(u) {
		return nil, m.fail(ctx, nil, "oidc: user "+u.Name+" is "+u.Status+" or locked")
	}
	mfa := p.MFA
	if len(mfa) == 0 {
		mfa = oidc.MFAMethods
	}
	if !claims.MFA(mfa) {
		return m.stepUp(ctx, u, id, claims.Subject)
	}
	method := MethodOIDC(cb.Provider, false)
	cookie, sess := m.newSession(u, method)
	if err := m.st.IdentitySignIn(ctx, id.ID, claims.Subject, nil, sess); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, m.fail(ctx, nil, "oidc: the link was bound to another subject meanwhile")
		}
		return nil, err
	}
	m.log.Info("signed in", "user", u.Name, "method", method, "amr", claims.AMR)
	return &OIDCResult{Cookie: cookie, Principal: &Principal{Name: u.Name, Scope: u.Scope, Method: method}}, nil
}

// verify trades the code for an ID token and checks it. A provider that
// cannot be reached is ErrProvider; a token that does not check out is a
// failed sign-in.
func (m *Manager) verify(ctx context.Context, c *oidc.Provider, code string, f oidcFlow) (*oidc.Claims, error) {
	provErr := func(err error) error {
		if errors.Is(err, oidc.ErrInvalid) {
			return m.fail(ctx, nil, "oidc: "+err.Error())
		}
		m.log.Warn("identity provider unavailable", "provider", f.Provider, "err", err)
		return fmt.Errorf("%w: %s", ErrProvider, f.Provider)
	}
	md, err := c.Discover(ctx)
	if err != nil {
		return nil, provErr(err)
	}
	raw, err := c.Exchange(ctx, md, code, f.Verifier)
	if err != nil {
		return nil, provErr(err)
	}
	keys, err := c.Keys(ctx, md)
	if err != nil {
		return nil, provErr(err)
	}
	claims, err := c.VerifyIDToken(raw, keys, f.Nonce, m.now())
	if err != nil {
		return nil, provErr(err)
	}
	return claims, nil
}

type stepUpFlow struct {
	Provider string `json:"provider"`
	Identity string `json:"identity"`
	Subject  string `json:"subject"`
}

// stepUp parks a verified provider sign-in until the account's passkey
// confirms it.
func (m *Manager) stepUp(ctx context.Context, u *store.UserRow, id *store.IdentityRow, subject string) (*OIDCResult, error) {
	pks, err := m.st.ListPasskeys(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	if len(pks) == 0 {
		return nil, m.fail(ctx, nil, "oidc: the provider reported no multi-factor sign-in and "+u.Name+" has no passkey for a step-up")
	}
	data, _ := json.Marshal(stepUpFlow{Provider: id.Provider, Identity: id.ID, Subject: subject})
	token := randomToken("icf_")
	if err := m.st.CreateAuthFlow(ctx, &store.AuthFlowRow{ID: crypto.HashToken(token), Kind: flowStepUp, UserID: u.ID, Challenge: []byte{0},
		Data: data, ExpiresAt: m.now().Add(FlowTTL)}); err != nil {
		return nil, err
	}
	m.log.Info("identity provider sign-in needs a passkey step-up", "user", u.Name, "provider", id.Provider)
	return &OIDCResult{StepUp: token}, nil
}

// StepUpBegin starts the passkey assertion of a step-up, limited to the
// account's own passkeys.
func (m *Manager) StepUpBegin(ctx context.Context, token string) (*PasskeyStart, error) {
	f, err := m.consumeFlow(ctx, token, flowStepUp)
	if err != nil {
		return nil, err
	}
	pks, err := m.st.ListPasskeys(ctx, f.UserID)
	if err != nil {
		return nil, err
	}
	flow, ch, err := m.newFlow(ctx, flowStepUpAuth, f.UserID, f.Data)
	if err != nil {
		return nil, err
	}
	opts := m.rp.RequestOptions(ch)
	for _, pk := range pks {
		id, err := base64.RawURLEncoding.DecodeString(pk.ID)
		if err != nil {
			continue
		}
		opts.AllowCredentials = append(opts.AllowCredentials, webauthn.CredentialDesc{Type: "public-key", ID: id, Transports: splitTransports(pk.Transports)})
	}
	return &PasskeyStart{Flow: flow, Options: opts}, nil
}

func splitTransports(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// StepUpFinish checks the account's passkey and opens the session the
// provider sign-in was waiting for.
func (m *Manager) StepUpFinish(ctx context.Context, flow string, resp *webauthn.AssertionResponse) (string, *Principal, error) {
	if resp == nil {
		return "", nil, invalid("credential is required")
	}
	f, err := m.consumeFlow(ctx, flow, flowStepUpAuth)
	if err != nil {
		return "", nil, err
	}
	var su stepUpFlow
	_ = json.Unmarshal(f.Data, &su) // written by stepUp
	u, err := m.st.GetUserByID(ctx, f.UserID)
	if err != nil {
		return "", nil, m.fail(ctx, nil, "step-up of a missing user")
	}
	if !m.usable(u) {
		return "", nil, m.fail(ctx, nil, "user "+u.Name+" is "+u.Status+" or locked")
	}
	pk, err := m.st.GetPasskey(ctx, base64.RawURLEncoding.EncodeToString(resp.RawID))
	if err != nil || pk.UserID != u.ID {
		return "", nil, m.fail(ctx, u, "step-up with a passkey that is not the account's")
	}
	handle, _ := base64.RawURLEncoding.DecodeString(u.Handle)
	cred := &webauthn.Credential{ID: resp.RawID, PublicKey: pk.PublicKey, Alg: pk.Alg, SignCount: uint32(pk.SignCount)} //nolint:gosec // stored from a uint32
	res, err := m.rp.VerifyAssertion(f.Challenge, cred, handle, resp)
	if err != nil {
		return "", nil, m.fail(ctx, u, err.Error())
	}
	method := MethodOIDC(su.Provider, true)
	cookie, sess := m.newSession(u, method)
	use := &store.PasskeyUse{ID: pk.ID, OldCount: pk.SignCount, NewCount: int64(res.SignCount), BackupState: res.BackupState}
	if err := m.st.IdentitySignIn(ctx, su.Identity, su.Subject, use, sess); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return "", nil, m.fail(ctx, u, "step-up raced another sign-in, or the link changed")
		}
		return "", nil, err
	}
	m.log.Info("signed in", "user", u.Name, "method", method, "passkey", pk.Name)
	return cookie, &Principal{Name: u.Name, Scope: u.Scope, Method: method}, nil
}
