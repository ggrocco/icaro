// Package accounts is user accounts and strong sign-in (ADR 0062): users
// with scopes, enrollment of a passkey and a TOTP authenticator, sign-in
// with a passkey or with a one-time code plus TOTP, recovery codes,
// lockout, and each user's management of their own factors. It opens the
// same browser sessions as ADR 0023, recording the user and the method.
package accounts

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"

	"icaro/internal/crypto"
	"icaro/internal/store"
	"icaro/internal/webauthn"
)

// Lifetimes and limits (ADR 0062).
const (
	EnrollTTL     = 24 * time.Hour
	LoginCodeTTL  = 2 * time.Minute
	FlowTTL       = 5 * time.Minute
	SessionTTL    = 12 * time.Hour
	RecentSignIn  = 10 * time.Minute
	MaxFailures   = 5
	LockFor       = 15 * time.Minute
	RecoveryCodes = 10
)

// Sign-in methods recorded on a session.
const (
	MethodPasskey   = "passkey"
	MethodLoginCode = "login-code+totp"
	MethodRecovery  = "recovery+totp"
)

// Flow kinds.
const (
	flowEnroll     = "enroll"
	flowLogin      = "login"
	flowAddPasskey = "add-passkey"
	flowTOTP       = "totp"
)

// Errors. ErrSignIn is every failed sign-in, whichever factor failed.
var (
	ErrNotFound     = errors.New("accounts: not found")
	ErrConflict     = errors.New("accounts: already exists")
	ErrInvalid      = errors.New("accounts: invalid")
	ErrSignIn       = errors.New("sign-in failed")
	ErrUnauthorized = errors.New("accounts: not signed in as a user")
	ErrStale        = errors.New("sign in again: changing your sign-in methods needs a sign-in within the last 10 minutes")
	ErrLastPasskey  = errors.New("accounts: the last passkey cannot be removed")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

var scopes = []string{store.ScopeRead, store.ScopeWrite, store.ScopeAdmin}

// Options configure a Manager.
type Options struct {
	Store *store.Store
	Key   *crypto.Key
	RP    webauthn.RP
	Log   *slog.Logger
	// Now is the clock; nil is time.Now. The store keeps its own clock.
	Now func() time.Time
	// Providers are the OpenID providers accounts may sign in with (ADR
	// 0063).
	Providers []Provider
}

// Manager owns accounts. It keeps no state of its own: the store is the
// source of truth, and every concurrent write is a compare-and-set there.
type Manager struct {
	st  *store.Store
	key *crypto.Key
	rp  webauthn.RP
	log *slog.Logger
	now func() time.Time
	// providers is read-only after New.
	providers map[string]*Provider
}

// New returns a Manager.
func New(o Options) *Manager {
	m := &Manager{st: o.Store, key: o.Key, rp: o.RP, log: o.Log, now: o.Now, providers: map[string]*Provider{}}
	for i := range o.Providers {
		m.providers[o.Providers[i].Name] = &o.Providers[i]
	}
	if m.log == nil {
		m.log = slog.Default()
	}
	if m.now == nil {
		m.now = time.Now
	}
	return m
}

// Prepare ends the browser sessions no account opened, which accounts
// mode does not allow, and purges expired flows and codes. The daemon
// calls it at start.
func (m *Manager) Prepare(ctx context.Context) error {
	n, err := m.st.DeleteNonUserUISessions(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		m.log.Info("accounts mode: ended browser sessions not opened by an account", "count", n)
	}
	return m.st.PurgeAuth(ctx)
}

// User is an account as the API serves it.
type User struct {
	Name          string     `json:"name"`
	DisplayName   string     `json:"display_name,omitempty"`
	Scope         string     `json:"scope"`
	Status        string     `json:"status"`
	CreatedAt     time.Time  `json:"created_at"`
	LastLoginAt   *time.Time `json:"last_login_at,omitempty"`
	LockedUntil   *time.Time `json:"locked_until,omitempty"`
	Passkeys      int        `json:"passkeys"`
	TOTP          bool       `json:"totp"`
	RecoveryCodes int        `json:"recovery_codes"`
	// Identities are the user's links to OpenID providers (ADR 0063).
	Identities []Identity `json:"identities"`
}

// Passkey is a registered passkey as the API serves it.
type Passkey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	// Synced is set for passkeys that may be backed up to a cloud
	// account (the backup-eligible flag).
	Synced bool `json:"synced"`
}

// Account is the signed-in user's own view.
type Account struct {
	User
	PasskeyList []Passkey `json:"passkey_list"`
	Method      string    `json:"method"`
	SignedInAt  time.Time `json:"signed_in_at"`
	// Recent says whether the factors can be changed without signing in
	// again.
	Recent bool `json:"recent"`
}

// Principal is who a new session belongs to.
type Principal struct {
	Name   string `json:"name"`
	Scope  string `json:"scope"`
	Method string `json:"method"`
}

func (m *Manager) view(ctx context.Context, u *store.UserRow) (*User, error) {
	pks, err := m.st.ListPasskeys(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	_, terr := m.st.GetTOTP(ctx, u.ID)
	if terr != nil && !errors.Is(terr, store.ErrNotFound) {
		return nil, terr
	}
	n, err := m.st.CountUserCodes(ctx, u.ID, store.CodeRecovery)
	if err != nil {
		return nil, err
	}
	ids, err := m.identities(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	out := &User{Name: u.Name, DisplayName: u.DisplayName, Scope: u.Scope, Status: u.Status, CreatedAt: u.CreatedAt,
		LastLoginAt: u.LastLoginAt, Passkeys: len(pks), TOTP: terr == nil, RecoveryCodes: n, Identities: ids}
	if u.LockedUntil != nil && u.LockedUntil.After(m.now()) {
		out.LockedUntil = u.LockedUntil
	}
	return out, nil
}

func mapStore(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, store.ErrConflict):
		return ErrConflict
	}
	return err
}

func (m *Manager) user(ctx context.Context, name string) (*store.UserRow, error) {
	u, err := m.st.GetUser(ctx, name)
	if err != nil {
		return nil, mapStore(err)
	}
	return u, nil
}

// --- administration ---

// NewUser is what an admin gives to create a user.
type NewUser struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Scope       string `json:"scope"`
}

func checkScope(s string) error {
	for _, v := range scopes {
		if s == v {
			return nil
		}
	}
	return invalid("scope must be read, write or admin, not %q", s)
}

func checkDisplayName(s string) error {
	if len(s) > 128 {
		return invalid("display name is longer than 128 bytes")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return invalid("display name has a control character")
		}
	}
	return nil
}

func randomHandle() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Create adds a pending user and returns them with their enrollment code.
func (m *Manager) Create(ctx context.Context, in NewUser) (*User, string, error) {
	if !nameRE.MatchString(in.Name) {
		return nil, "", invalid("name %q must match %s", in.Name, nameRE)
	}
	if in.Scope == "" {
		in.Scope = store.ScopeRead
	}
	if err := checkScope(in.Scope); err != nil {
		return nil, "", err
	}
	if err := checkDisplayName(in.DisplayName); err != nil {
		return nil, "", err
	}
	u := &store.UserRow{ID: store.NewID(), Name: in.Name, DisplayName: in.DisplayName, Scope: in.Scope, Status: store.UserPending, Handle: randomHandle()}
	code := randomToken(enrollPrefix)
	exp := m.now().Add(EnrollTTL)
	if err := m.st.CreateUser(ctx, u, &store.UserCodeRow{ID: hashCode(code), UserID: u.ID, Kind: store.CodeEnroll, ExpiresAt: &exp}); err != nil {
		return nil, "", mapStore(err)
	}
	m.log.Info("user created", "user", u.Name, "scope", u.Scope)
	v, err := m.view(ctx, u)
	return v, code, err
}

// List returns every user.
func (m *Manager) List(ctx context.Context) ([]User, error) {
	rows, err := m.st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		v, err := m.view(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// Get returns one user.
func (m *Manager) Get(ctx context.Context, name string) (*User, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, err
	}
	return m.view(ctx, u)
}

// Update changes a user's scope and display name; nil leaves one as is.
// A new scope ends the user's sessions.
type Update struct {
	Scope       *string `json:"scope,omitempty"`
	DisplayName *string `json:"display_name,omitempty"`
}

// Update applies an Update.
func (m *Manager) Update(ctx context.Context, name string, in Update) (*User, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, err
	}
	if in.Scope != nil && *in.Scope != u.Scope {
		if err := checkScope(*in.Scope); err != nil {
			return nil, err
		}
		if err := m.st.SetUserScope(ctx, u.ID, *in.Scope); err != nil {
			return nil, mapStore(err)
		}
		m.log.Info("user scope changed", "user", name, "scope", *in.Scope)
	}
	if in.DisplayName != nil {
		if err := checkDisplayName(*in.DisplayName); err != nil {
			return nil, err
		}
		if err := m.st.SetUserDisplayName(ctx, u.ID, *in.DisplayName); err != nil {
			return nil, mapStore(err)
		}
	}
	return m.Get(ctx, name)
}

// Disable disables a user and ends their sessions.
func (m *Manager) Disable(ctx context.Context, name string) (*User, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := m.st.DisableUser(ctx, u.ID); err != nil {
		return nil, mapStore(err)
	}
	m.log.Info("user disabled", "user", name)
	return m.Get(ctx, name)
}

// Enable re-enables a disabled user, and clears a lockout.
func (m *Manager) Enable(ctx context.Context, name string) (*User, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, err
	}
	if u.Status != store.UserDisabled {
		return nil, invalid("user %s is not disabled", name)
	}
	if err := m.st.EnableUser(ctx, u.ID); err != nil {
		return nil, mapStore(err)
	}
	m.log.Info("user enabled", "user", name)
	return m.Get(ctx, name)
}

// Reset removes every factor and session of a user, makes them pending,
// and returns a new enrollment code.
func (m *Manager) Reset(ctx context.Context, name string) (*User, string, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return nil, "", err
	}
	code := randomToken(enrollPrefix)
	exp := m.now().Add(EnrollTTL)
	if err := m.st.ResetUser(ctx, u.ID, &store.UserCodeRow{ID: hashCode(code), UserID: u.ID, Kind: store.CodeEnroll, ExpiresAt: &exp}); err != nil {
		return nil, "", mapStore(err)
	}
	m.log.Info("user reset", "user", name)
	v, err := m.Get(ctx, name)
	return v, code, err
}

// Delete removes a user and everything of theirs.
func (m *Manager) Delete(ctx context.Context, name string) error {
	u, err := m.user(ctx, name)
	if err != nil {
		return err
	}
	if err := m.st.DeleteUser(ctx, u.ID); err != nil {
		return mapStore(err)
	}
	m.log.Info("user deleted", "user", name)
	return nil
}

// LoginCode mints a 2-minute single-use login code for an active user;
// with a TOTP code it signs them in. Only the socket may ask (ADR 0062).
func (m *Manager) LoginCode(ctx context.Context, name string) (string, error) {
	u, err := m.user(ctx, name)
	if err != nil {
		return "", err
	}
	if u.Status != store.UserActive {
		return "", invalid("user %s is %s, not active", name, u.Status)
	}
	code := randomToken(loginPrefix)
	exp := m.now().Add(LoginCodeTTL)
	if err := m.st.CreateUserCode(ctx, &store.UserCodeRow{ID: hashCode(code), UserID: u.ID, Kind: store.CodeLogin, ExpiresAt: &exp}); err != nil {
		return "", err
	}
	return code, nil
}

// --- flows and sessions ---

func (m *Manager) newFlow(ctx context.Context, kind, userID string, data []byte) (token string, challenge []byte, err error) {
	challenge = make([]byte, 32)
	_, _ = rand.Read(challenge) // never fails (crypto/rand)
	token = randomToken("icf_")
	err = m.st.CreateAuthFlow(ctx, &store.AuthFlowRow{ID: crypto.HashToken(token), Kind: kind, UserID: userID, Challenge: challenge, Data: data, ExpiresAt: m.now().Add(FlowTTL)})
	return token, challenge, err
}

func (m *Manager) consumeFlow(ctx context.Context, token, kind string) (*store.AuthFlowRow, error) {
	f, err := m.st.ConsumeAuthFlow(ctx, crypto.HashToken(token), kind)
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid("the sign-in ceremony expired or was already used; start again")
	}
	return f, err
}

func (m *Manager) newSession(u *store.UserRow, method string) (string, *store.UISessionRow) {
	cookie := randomToken("")
	return cookie, &store.UISessionRow{ID: crypto.HashToken(cookie), Kind: store.UISession, Name: u.Name, Scope: u.Scope,
		UserID: u.ID, Method: method, ExpiresAt: m.now().Add(SessionTTL)}
}

func (m *Manager) usable(u *store.UserRow) bool {
	return u.Status == store.UserActive && (u.LockedUntil == nil || !u.LockedUntil.After(m.now()))
}

// fail records a failed sign-in for u (when known) and returns ErrSignIn.
// Why it failed is logged, never answered.
func (m *Manager) fail(ctx context.Context, u *store.UserRow, why string) error {
	if u == nil {
		m.log.Warn("sign-in failed", "reason", why)
		return ErrSignIn
	}
	locked, err := m.st.RecordLoginFailure(ctx, u.ID, MaxFailures, LockFor)
	if err != nil {
		m.log.Error("recording a failed sign-in", "user", u.Name, "err", err)
	}
	m.log.Warn("sign-in failed", "user", u.Name, "reason", why)
	if locked {
		m.log.Warn("account locked after repeated failed sign-ins", "user", u.Name, "for", LockFor)
	}
	return ErrSignIn
}

// --- enrollment ---

// EnrollStart is what the browser needs to enroll.
type EnrollStart struct {
	Flow        string                   `json:"flow"`
	Name        string                   `json:"name"`
	DisplayName string                   `json:"display_name,omitempty"`
	Options     webauthn.CreationOptions `json:"options"`
	TOTPSecret  string                   `json:"totp_secret"`
	TOTPURI     string                   `json:"totp_uri"`
}

// EnrollBegin checks an enrollment code and starts the ceremony: passkey
// creation options and a new TOTP secret to confirm.
func (m *Manager) EnrollBegin(ctx context.Context, code string) (*EnrollStart, error) {
	_ = m.st.PurgeAuth(ctx)
	c, err := m.st.GetUserCode(ctx, hashCode(code), store.CodeEnroll)
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid("this enrollment link is not valid: it expired, was used, or was replaced")
	}
	if err != nil {
		return nil, err
	}
	u, err := m.st.GetUserByID(ctx, c.UserID)
	if err != nil {
		return nil, mapStore(err)
	}
	if u.Status != store.UserPending {
		return nil, invalid("user %s is %s, not pending enrollment", u.Name, u.Status)
	}
	secret := newTOTPSecret()
	sealed, err := m.key.Seal(secret)
	if err != nil {
		return nil, err
	}
	flow, ch, err := m.newFlow(ctx, flowEnroll, u.ID, sealed)
	if err != nil {
		return nil, err
	}
	return &EnrollStart{
		Flow: flow, Name: u.Name, DisplayName: u.DisplayName,
		Options:    m.rp.CreationOptions(m.webUser(u), ch, nil),
		TOTPSecret: b32.EncodeToString(secret), TOTPURI: totpURI(m.rpName(), u.Name, secret),
	}, nil
}

func (m *Manager) rpName() string {
	if m.rp.Name != "" {
		return m.rp.Name
	}
	return "Ícaro"
}

func (m *Manager) webUser(u *store.UserRow) webauthn.User {
	h, _ := base64.RawURLEncoding.DecodeString(u.Handle)
	display := u.DisplayName
	if display == "" {
		display = u.Name
	}
	return webauthn.User{ID: h, Name: u.Name, DisplayName: display}
}

// EnrollFinish is the browser's answer.
type EnrollFinish struct {
	Code        string                         `json:"code"`
	Flow        string                         `json:"flow"`
	Credential  *webauthn.RegistrationResponse `json:"credential"`
	PasskeyName string                         `json:"passkey_name"`
	TOTP        string                         `json:"totp"`
}

// Enrolled is a finished enrollment: the session cookie and the recovery
// codes, shown once.
type Enrolled struct {
	Cookie        string
	Principal     Principal
	RecoveryCodes []string
}

func passkeyName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Passkey", nil
	}
	if len(s) > 64 {
		return "", invalid("passkey name is longer than 64 bytes")
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", invalid("passkey name has a control character")
	}
	return s, nil
}

func passkeyRow(userID, name string, c *webauthn.Credential) *store.PasskeyRow {
	return &store.PasskeyRow{
		ID: base64.RawURLEncoding.EncodeToString(c.ID), UserID: userID, Name: name, PublicKey: c.PublicKey, Alg: c.Alg,
		SignCount: int64(c.SignCount), AAGUID: hex.EncodeToString(c.AAGUID), BackupEligible: c.BackupEligible,
		BackupState: c.BackupState, Transports: strings.Join(c.Transports, ","),
	}
}

func newRecoverySet() (plain, hashes []string) {
	for range RecoveryCodes {
		c := newRecoveryCode()
		plain, hashes = append(plain, c), append(hashes, hashCode(c))
	}
	return plain, hashes
}

// EnrollFinish verifies the passkey and the TOTP code and activates the
// account, all at once.
func (m *Manager) EnrollFinish(ctx context.Context, in EnrollFinish) (*Enrolled, error) {
	if in.Credential == nil {
		return nil, invalid("credential is required")
	}
	name, err := passkeyName(in.PasskeyName)
	if err != nil {
		return nil, err
	}
	f, err := m.consumeFlow(ctx, in.Flow, flowEnroll)
	if err != nil {
		return nil, err
	}
	c, err := m.st.GetUserCode(ctx, hashCode(in.Code), store.CodeEnroll)
	if err != nil || c.UserID != f.UserID {
		return nil, invalid("this enrollment link is not valid: it expired, was used, or was replaced")
	}
	u, err := m.st.GetUserByID(ctx, f.UserID)
	if err != nil {
		return nil, mapStore(err)
	}
	cred, err := m.rp.VerifyRegistration(f.Challenge, in.Credential)
	if err != nil {
		m.log.Warn("enrollment passkey refused", "user", u.Name, "err", err)
		return nil, invalid("the passkey was refused: %v", err)
	}
	secret, err := m.key.Open(f.Data)
	if err != nil {
		return nil, err
	}
	step, ok := checkTOTP(secret, in.TOTP, m.now(), 0)
	if !ok {
		return nil, invalid("the authenticator code is wrong; check the device clock and start again")
	}
	sealed, err := m.key.Seal(secret)
	if err != nil {
		return nil, err
	}
	plain, hashes := newRecoverySet()
	cookie, sess := m.newSession(u, MethodPasskey)
	err = m.st.ActivateUser(ctx, &store.Activation{
		UserID: u.ID, EnrollCode: c.ID, Passkey: passkeyRow(u.ID, name, cred),
		TOTP: &store.TOTPRow{UserID: u.ID, SecretCT: sealed, LastStep: step}, Recovery: hashes, Session: sess,
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid("this enrollment link is not valid: it expired, was used, or was replaced")
	}
	if err != nil {
		return nil, mapStore(err)
	}
	m.log.Info("user enrolled", "user", u.Name)
	return &Enrolled{Cookie: cookie, Principal: Principal{Name: u.Name, Scope: u.Scope, Method: MethodPasskey}, RecoveryCodes: plain}, nil
}

// --- sign-in ---

// PasskeyStart is what the browser needs to sign in with a passkey.
type PasskeyStart struct {
	Flow    string                  `json:"flow"`
	Options webauthn.RequestOptions `json:"options"`
}

// PasskeyBegin starts a passkey sign-in with any discoverable credential.
func (m *Manager) PasskeyBegin(ctx context.Context) (*PasskeyStart, error) {
	_ = m.st.PurgeAuth(ctx)
	flow, ch, err := m.newFlow(ctx, flowLogin, "", nil)
	if err != nil {
		return nil, err
	}
	return &PasskeyStart{Flow: flow, Options: m.rp.RequestOptions(ch)}, nil
}

// PasskeyFinish verifies an assertion and opens a session.
func (m *Manager) PasskeyFinish(ctx context.Context, flow string, resp *webauthn.AssertionResponse) (string, *Principal, error) {
	if resp == nil {
		return "", nil, invalid("credential is required")
	}
	f, err := m.consumeFlow(ctx, flow, flowLogin)
	if err != nil {
		return "", nil, err
	}
	pk, err := m.st.GetPasskey(ctx, base64.RawURLEncoding.EncodeToString(resp.RawID))
	if err != nil {
		return "", nil, m.fail(ctx, nil, "unknown passkey")
	}
	u, err := m.st.GetUserByID(ctx, pk.UserID)
	if err != nil {
		return "", nil, m.fail(ctx, nil, "passkey of a missing user")
	}
	if !m.usable(u) {
		return "", nil, m.fail(ctx, nil, "user "+u.Name+" is "+u.Status+" or locked")
	}
	handle, _ := base64.RawURLEncoding.DecodeString(u.Handle)
	cred := &webauthn.Credential{ID: resp.RawID, PublicKey: pk.PublicKey, Alg: pk.Alg, SignCount: uint32(pk.SignCount)} //nolint:gosec // stored from a uint32
	res, err := m.rp.VerifyAssertion(f.Challenge, cred, handle, resp)
	if err != nil {
		return "", nil, m.fail(ctx, u, err.Error())
	}
	cookie, sess := m.newSession(u, MethodPasskey)
	if err := m.st.PasskeySignIn(ctx, pk.ID, pk.SignCount, int64(res.SignCount), res.BackupState, sess); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return "", nil, m.fail(ctx, u, "passkey used concurrently")
		}
		return "", nil, err
	}
	m.log.Info("signed in", "user", u.Name, "method", MethodPasskey, "passkey", pk.Name)
	return cookie, &Principal{Name: u.Name, Scope: u.Scope, Method: MethodPasskey}, nil
}

// Fallback signs in with a one-time code (a socket-minted login code or a
// recovery code) plus a TOTP code.
func (m *Manager) Fallback(ctx context.Context, name, code, totp string) (string, *Principal, error) {
	u, err := m.st.GetUser(ctx, name)
	if err != nil {
		return "", nil, m.fail(ctx, nil, "unknown user")
	}
	if !m.usable(u) {
		return "", nil, m.fail(ctx, nil, "user "+u.Name+" is "+u.Status+" or locked")
	}
	t, err := m.st.GetTOTP(ctx, u.ID)
	if err != nil {
		return "", nil, m.fail(ctx, u, "no TOTP authenticator")
	}
	secret, err := m.key.Open(t.SecretCT)
	if err != nil {
		return "", nil, err
	}
	step, ok := checkTOTP(secret, totp, m.now(), t.LastStep)
	if !ok {
		return "", nil, m.fail(ctx, u, "wrong or reused TOTP code")
	}
	h := hashCode(code)
	kind, method := store.CodeLogin, MethodLoginCode
	if _, err := m.st.GetUserCode(ctx, h, store.CodeLogin); err != nil {
		kind, method = store.CodeRecovery, MethodRecovery
	}
	cookie, sess := m.newSession(u, method)
	_, err = m.st.FallbackSignIn(ctx, u.ID, h, []string{kind}, step, sess)
	switch {
	case errors.Is(err, store.ErrConflict):
		return "", nil, m.fail(ctx, u, "TOTP code used concurrently")
	case errors.Is(err, store.ErrNotFound):
		return "", nil, m.fail(ctx, u, "wrong, used or expired one-time code")
	case err != nil:
		return "", nil, err
	}
	m.log.Info("signed in", "user", u.Name, "method", method)
	if method == MethodRecovery {
		left, _ := m.st.CountUserCodes(ctx, u.ID, store.CodeRecovery)
		m.log.Warn("recovery code used", "user", u.Name, "left", left)
	}
	return cookie, &Principal{Name: u.Name, Scope: u.Scope, Method: method}, nil
}
