package session

import (
	"context"
	"errors"
	"io"

	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/store"
)

// DesktopVNC is where a desktop session's VNC server listens, on the
// container's loopback (images/agent-browser/icaro-desktop).
const DesktopVNC = "127.0.0.1:5900"

// DesktopTarget is what the desktop viewer needs to know about a session.
type DesktopTarget struct {
	SessionID string
	Profile   string
	ProjectID string
}

// Desktop checks that session id is running with a desktop.
func (m *Manager) Desktop(ctx context.Context, id string) (*DesktopTarget, error) {
	row, err := m.desktopRow(ctx, id)
	if err != nil {
		return nil, err
	}
	return &DesktopTarget{SessionID: row.ID, Profile: row.Profile, ProjectID: row.ProjectID}, nil
}

func (m *Manager) desktopRow(ctx context.Context, id string) (*store.SessionRow, error) {
	row, err := m.o.Store.GetSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !m.o.Config.Profiles[row.Profile].HasDesktop() {
		return nil, invalid("session %s has no desktop (profile %s)", id, row.Profile)
	}
	if row.Status != StatusRunning || row.ContainerID == "" {
		return nil, invalid("session %s is %s, not running", id, row.Status)
	}
	return row, nil
}

// DesktopStream connects in and out to the VNC server of session id
// through `icaro tcp-relay`, run in the container: no port is published
// and no route reaches the session (ADR 0044). It returns when the relay
// ends or ctx is done.
func (m *Manager) DesktopStream(ctx context.Context, id string, in io.Reader, out io.Writer) error {
	row, err := m.desktopRow(ctx, id)
	if err != nil {
		return err
	}
	var stderr tail
	code, err := m.o.Execer.Exec(ctx, row.ContainerID, docker.ExecOptions{
		Cmd: []string{"icaro", "tcp-relay", DesktopVNC}, User: m.User(), Workdir: container.WorkspacePath, StdinStream: in,
	}, out, &stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return invalid("the desktop relay exited %d: %s", code, stderr.String())
	}
	return nil
}
