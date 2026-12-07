package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"icaro/internal/container"
	"icaro/internal/creds"
	"icaro/internal/crypto"
	"icaro/internal/inject"
	"icaro/internal/store"
)

// The credential-injection half of the manager (ADR 0028). A session of a
// profile with `inject` gets, instead of a provider key, a capability
// token: inject.TokenPrefix + session id + "." + 32 random bytes. It only
// means something to the daemon's injector, reached through the profile's
// egress proxy; the store keeps its hash, each start issues a new one, and
// it stops working when the session stops, is orphaned or is removed.

// injectEnv issues the session's token and returns the provider variables
// for its container: base URLs on the proxy's relay and the token as the
// API key. A profile without inject gets nothing.
func (m *Manager) injectEnv(ctx context.Context, row *store.SessionRow, providers map[string]string, att container.Attachment) ([]string, error) {
	env, _, err := m.sessionToken(ctx, row, providers, att, false)
	return env, err
}

// sessionToken issues the session's capability token when it injects
// credentials or reaches its MCP server over the relay (relay, a microVM
// session: ADR 0048), and returns the provider variables and the token.
// One token serves both; issuing replaces the previous one.
func (m *Manager) sessionToken(ctx context.Context, row *store.SessionRow, providers map[string]string, att container.Attachment, relay bool) ([]string, string, error) {
	if len(providers) == 0 && !relay {
		return nil, "", nil
	}
	if att.Inject == "" {
		if relay {
			return nil, "", fmt.Errorf("profile %s runs in a microVM but its egress proxy has no relay for the session's MCP server", row.Profile)
		}
		return nil, "", fmt.Errorf("profile %s injects credentials but its egress proxy has no injection relay", row.Profile)
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails (crypto/rand)
	token := inject.TokenPrefix + row.ID + "." + base64.RawURLEncoding.EncodeToString(raw)
	if err := m.o.Store.PutInjectToken(ctx, row.ID, crypto.HashToken(token)); err != nil {
		return nil, "", fmt.Errorf("injection token: %w", err)
	}
	if len(providers) == 0 {
		return nil, token, nil
	}
	return inject.Env(att.Inject, providers, token), token, nil
}

// relayMCP reports whether a session reaches its MCP server over the
// egress relay instead of a Unix socket: an agent session with memory, or
// a bot session with its tools, on a microVM runtime, where a socket
// cannot cross virtiofs (ADR 0048, ADR 0051).
func (m *Manager) relayMCP(row *store.SessionRow) bool {
	served := row.Kind == KindAgent && m.o.Memory != nil || row.Kind == KindBot && m.o.Bots != nil
	return served && container.IsMicroVM(m.o.Config.Profiles[row.Profile].Runtime)
}

// mcpTokenFile is the host path of a relay session's token, mounted at
// creds.MCPTokenFile.
func (m *Manager) mcpTokenFile(id string) string { return filepath.Join(m.icaroDir(id), "mcp.token") }

// MCPIdentity is the MCP scope of a session that reaches its MCP server
// over the relay; the relay has already authorized its token
// (inject.MCPSessions). Any other session is refused.
func (m *Manager) MCPIdentity(ctx context.Context, id string) (Identity, error) {
	row, err := m.o.Store.GetSession(ctx, id)
	if err != nil {
		return Identity{}, err
	}
	if !m.relayMCP(row) {
		return Identity{}, invalid("session %s does not reach its MCP server over the relay", id)
	}
	var proj *store.Project
	if row.Kind != KindBot {
		if proj, err = m.o.Store.GetProject(ctx, row.ProjectID); err != nil {
			return Identity{}, fmt.Errorf("project: %w", err)
		}
	}
	agent, _ := creds.LookupAgent(m.o.Config.Profiles[row.Profile].Agent)
	return m.identity(row, proj, agent.Name), nil
}

// revokeInject forgets a session's token; the session-status check in
// Authorize refuses it anyway, this keeps no stale hash around.
func (m *Manager) revokeInject(ctx context.Context, id string) {
	if err := m.o.Store.DeleteInjectToken(ctx, id); err != nil {
		m.o.Log.Warn("revoke injection token", "session", id, "err", err)
	}
}

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", inject.ErrRefused, fmt.Sprintf(format, args...))
}

// Authorize implements inject.Authorizer: token must be the current token
// of a running agent session of profile.
func (m *Manager) Authorize(ctx context.Context, profile, token string) (string, error) {
	rest, ok := strings.CutPrefix(token, inject.TokenPrefix)
	id, secret, ok2 := strings.Cut(rest, ".")
	if !ok || !ok2 || id == "" || secret == "" {
		return "", refused("not an injection token")
	}
	row, err := m.o.Store.GetSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", refused("no session %s", id)
	}
	if err != nil {
		return "", err
	}
	if (!interactive(row.Kind) && row.Kind != KindStep) || row.Profile != profile {
		return "", refused("session %s is not an agent session of profile %s", id, profile)
	}
	if row.Status != StatusRunning {
		return "", refused("session %s is %s", id, row.Status)
	}
	want, err := m.o.Store.InjectTokenHash(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", refused("session %s has no injection token", id)
	}
	if err != nil {
		return "", err
	}
	if !crypto.ConstantTimeEqual(crypto.HashToken(token), want) {
		return "", refused("stale or forged token for session %s", id)
	}
	return id, nil
}

// ContainerIDs are the uid and gid session containers run as (and the
// egress proxy, when it relays credential injection).
func (m *Manager) ContainerIDs() (uid, gid int) { return m.o.UID, m.o.GID }

var _ inject.Authorizer = (*Manager)(nil)
