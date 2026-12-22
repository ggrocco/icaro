package accounts

import (
	"context"
	"encoding/base64"
	"errors"

	"icaro/internal/crypto"
	"icaro/internal/store"
	"icaro/internal/webauthn"
)

// session resolves a browser session cookie to its row and user. A
// session no account opened is ErrUnauthorized.
func (m *Manager) session(ctx context.Context, cookie string) (*store.UISessionRow, *store.UserRow, error) {
	if cookie == "" {
		return nil, nil, ErrUnauthorized
	}
	s, err := m.st.GetUISession(ctx, crypto.HashToken(cookie), store.UISession)
	if err != nil || s.UserID == "" {
		return nil, nil, ErrUnauthorized
	}
	u, err := m.st.GetUserByID(ctx, s.UserID)
	if err != nil || u.Status != store.UserActive {
		return nil, nil, ErrUnauthorized
	}
	return s, u, nil
}

func (m *Manager) recent(s *store.UISessionRow) bool {
	return m.now().Sub(s.CreatedAt) <= RecentSignIn
}

// recentSession is session for a change of factors: it must be recent.
func (m *Manager) recentSession(ctx context.Context, cookie string) (*store.UserRow, error) {
	s, u, err := m.session(ctx, cookie)
	if err != nil {
		return nil, err
	}
	if !m.recent(s) {
		return nil, ErrStale
	}
	return u, nil
}

// Account returns the signed-in user's own view.
func (m *Manager) Account(ctx context.Context, cookie string) (*Account, error) {
	s, u, err := m.session(ctx, cookie)
	if err != nil {
		return nil, err
	}
	v, err := m.view(ctx, u)
	if err != nil {
		return nil, err
	}
	pks, err := m.st.ListPasskeys(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	list := make([]Passkey, 0, len(pks))
	for _, p := range pks {
		list = append(list, Passkey{ID: p.ID, Name: p.Name, CreatedAt: p.CreatedAt, LastUsedAt: p.LastUsedAt, Synced: p.BackupEligible})
	}
	return &Account{User: *v, PasskeyList: list, Method: s.Method, SignedInAt: s.CreatedAt, Recent: m.recent(s)}, nil
}

// AddPasskeyBegin starts registering another passkey.
func (m *Manager) AddPasskeyBegin(ctx context.Context, cookie string) (*PasskeyCreate, error) {
	u, err := m.recentSession(ctx, cookie)
	if err != nil {
		return nil, err
	}
	pks, err := m.st.ListPasskeys(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	exclude := make([]webauthn.CredentialDesc, 0, len(pks))
	for _, p := range pks {
		id, _ := base64.RawURLEncoding.DecodeString(p.ID)
		exclude = append(exclude, webauthn.CredentialDesc{Type: "public-key", ID: id})
	}
	flow, ch, err := m.newFlow(ctx, flowAddPasskey, u.ID, nil)
	if err != nil {
		return nil, err
	}
	return &PasskeyCreate{Flow: flow, Options: m.rp.CreationOptions(m.webUser(u), ch, exclude)}, nil
}

// PasskeyCreate is what the browser needs to register a passkey.
type PasskeyCreate struct {
	Flow    string                   `json:"flow"`
	Options webauthn.CreationOptions `json:"options"`
}

// AddPasskeyFinish verifies and stores the new passkey.
func (m *Manager) AddPasskeyFinish(ctx context.Context, cookie, flow, name string, resp *webauthn.RegistrationResponse) (*Passkey, error) {
	if resp == nil {
		return nil, invalid("credential is required")
	}
	name, err := passkeyName(name)
	if err != nil {
		return nil, err
	}
	u, err := m.recentSession(ctx, cookie)
	if err != nil {
		return nil, err
	}
	f, err := m.consumeFlow(ctx, flow, flowAddPasskey)
	if err != nil {
		return nil, err
	}
	if f.UserID != u.ID {
		return nil, invalid("this ceremony belongs to another user")
	}
	cred, err := m.rp.VerifyRegistration(f.Challenge, resp)
	if err != nil {
		return nil, invalid("the passkey was refused: %v", err)
	}
	row := passkeyRow(u.ID, name, cred)
	if err := m.st.AddPasskey(ctx, row); err != nil {
		return nil, mapStore(err)
	}
	m.log.Info("passkey added", "user", u.Name, "passkey", name)
	return &Passkey{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt, Synced: row.BackupEligible}, nil
}

// RemovePasskey removes one of the user's passkeys, never the last.
func (m *Manager) RemovePasskey(ctx context.Context, cookie, id string) error {
	u, err := m.recentSession(ctx, cookie)
	if err != nil {
		return err
	}
	err = m.st.DeletePasskey(ctx, u.ID, id)
	if errors.Is(err, store.ErrLastPasskey) {
		return ErrLastPasskey
	}
	if err != nil {
		return mapStore(err)
	}
	m.log.Info("passkey removed", "user", u.Name, "passkey", id)
	return nil
}

// TOTPStart is a new TOTP secret to confirm.
type TOTPStart struct {
	Flow   string `json:"flow"`
	Secret string `json:"secret"`
	URI    string `json:"uri"`
}

// TOTPBegin starts replacing the user's TOTP authenticator.
func (m *Manager) TOTPBegin(ctx context.Context, cookie string) (*TOTPStart, error) {
	u, err := m.recentSession(ctx, cookie)
	if err != nil {
		return nil, err
	}
	secret := newTOTPSecret()
	sealed, err := m.key.Seal(secret)
	if err != nil {
		return nil, err
	}
	flow, _, err := m.newFlow(ctx, flowTOTP, u.ID, sealed)
	if err != nil {
		return nil, err
	}
	return &TOTPStart{Flow: flow, Secret: b32.EncodeToString(secret), URI: totpURI(m.rpName(), u.Name, secret)}, nil
}

// TOTPFinish confirms the new secret with a code from it and replaces the
// old one.
func (m *Manager) TOTPFinish(ctx context.Context, cookie, flow, code string) error {
	u, err := m.recentSession(ctx, cookie)
	if err != nil {
		return err
	}
	f, err := m.consumeFlow(ctx, flow, flowTOTP)
	if err != nil {
		return err
	}
	if f.UserID != u.ID {
		return invalid("this ceremony belongs to another user")
	}
	secret, err := m.key.Open(f.Data)
	if err != nil {
		return err
	}
	step, ok := checkTOTP(secret, code, m.now(), 0)
	if !ok {
		return invalid("the authenticator code is wrong; check the device clock and start again")
	}
	if err := m.st.PutTOTP(ctx, &store.TOTPRow{UserID: u.ID, SecretCT: f.Data, LastStep: step}); err != nil {
		return err
	}
	m.log.Info("TOTP authenticator replaced", "user", u.Name)
	return nil
}

// RegenerateRecovery replaces the user's recovery codes and returns the
// new ones, shown once.
func (m *Manager) RegenerateRecovery(ctx context.Context, cookie string) ([]string, error) {
	u, err := m.recentSession(ctx, cookie)
	if err != nil {
		return nil, err
	}
	plain, hashes := newRecoverySet()
	if err := m.st.ReplaceRecoveryCodes(ctx, u.ID, hashes); err != nil {
		return nil, err
	}
	m.log.Info("recovery codes regenerated", "user", u.Name)
	return plain, nil
}
