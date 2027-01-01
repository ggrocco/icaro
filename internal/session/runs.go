package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"icaro/internal/store"
)

// The run-session half of the manager (ADR 0010): a workflow run owns one
// session whose workspace its image steps share.

// StartRun creates the run session, or returns it after a restart.
func (m *Manager) StartRun(ctx context.Context, runID, profile string) (RunWorkspace, error) {
	if row, err := m.o.Store.GetSessionByRun(ctx, runID); err == nil {
		if row.Status != StatusRunning {
			row.Status, row.Error = StatusRunning, ""
			if err := m.o.Store.UpdateSession(ctx, row); err != nil {
				return RunWorkspace{}, err
			}
		}
		if err := os.MkdirAll(row.WorktreePath, 0o700); err != nil {
			return RunWorkspace{}, err
		}
		return RunWorkspace{SessionID: row.ID, Dir: row.WorktreePath}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return RunWorkspace{}, err
	}
	if profile == "" {
		profile = m.o.Config.Workflows.Profile
	}
	if _, ok := m.o.Config.Profiles[profile]; !ok {
		return RunWorkspace{}, invalid("unknown profile %q", profile)
	}
	dir := filepath.Join(m.layout.Runs(), runID, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return RunWorkspace{}, err
	}
	m.chownForContainer(dir)
	row := &store.SessionRow{Kind: KindRun, Profile: profile, RunID: runID, WorktreePath: dir, Status: StatusRunning}
	if err := m.o.Store.CreateSession(ctx, row); err != nil {
		return RunWorkspace{}, err
	}
	return RunWorkspace{SessionID: row.ID, Dir: dir}, nil
}

// RepoWorktree resolves ref@revision once per run: the repository is
// cloned into the cache (or fetched once for this run), and cloned from
// there into a detached checkout that the run's steps share.
func (m *Manager) RepoWorktree(ctx context.Context, sessionID, ref, revision string) (string, error) {
	if ref == "" {
		return "", invalid("repository ref is empty")
	}
	rev := revision
	if rev == "" {
		rev = "HEAD"
	}
	select {
	case m.gitLock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-m.gitLock }()

	if r, err := m.o.Store.GetSessionRepo(ctx, sessionID, ref, rev); err == nil {
		if _, err := os.Stat(r.Path); err == nil {
			return r.Path, nil
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	row, err := m.o.Store.GetSession(ctx, sessionID)
	if err != nil {
		return "", err
	}
	cache := filepath.Join(m.layout.Repos(), repoKey(ref)+".git")
	known, err := m.o.Store.ListSessionRepos(ctx, sessionID)
	if err != nil {
		return "", err
	}
	fetched := false
	for _, k := range known {
		if k.Ref == ref {
			fetched = true
		}
	}
	_, statErr := os.Stat(cache)
	if errors.Is(statErr, os.ErrNotExist) || !fetched {
		header := m.fetchHeader(ctx, ref)
		if errors.Is(statErr, os.ErrNotExist) {
			if err := os.MkdirAll(m.layout.Repos(), 0o700); err != nil {
				return "", err
			}
			if _, err := gitSourceAuth(ctx, m.layout.Repos(), ref, header, "clone", "--mirror", "--quiet", ref, cache); err != nil {
				return "", err
			}
		} else if _, err := gitSourceAuth(ctx, cache, ref, header, "remote", "update", "--prune"); err != nil {
			return "", err
		}
	}
	if err := m.o.Store.TouchRepository(ctx, ref, cache); err != nil {
		return "", err
	}
	commit, err := git(ctx, cache, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", invalid("revision %q not found in %s", rev, ref)
	}
	target := filepath.Join(filepath.Dir(row.WorktreePath), "repos", repoKey(ref)+"-"+repoKey(rev)[len(repoKey(rev))-12:])
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	_ = os.RemoveAll(target)
	// A local clone, not a worktree: a step sees only /workspace, and a
	// worktree's metadata lives in the cache. The clone hardlinks the
	// cache's objects, so any commit the cache has (a pull request's
	// head included) can be checked out, and origin names the source.
	// The cache is the daemon's own, so the file transport is allowed
	// for it, as for the source.
	if _, err := gitSource(ctx, m.layout.Repos(), "clone", "--quiet", "--no-checkout", cache, target); err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", commit},
		{"remote", "set-url", "origin", ref},
	} {
		if _, err := git(ctx, target, args...); err != nil {
			_ = os.RemoveAll(target)
			return "", err
		}
	}
	m.chownForContainer(target)
	if err := m.o.Store.AddSessionRepo(ctx, &store.SessionRepo{SessionID: sessionID, Ref: ref, Revision: rev, Path: target}); err != nil {
		return "", err
	}
	return target, nil
}

// fetchHeader asks RepoAuth for the header of a fetch of ref. A source
// it cannot authorize is fetched without one, as before: a public
// repository still works, and a private one fails in git's own words.
func (m *Manager) fetchHeader(ctx context.Context, ref string) string {
	if m.o.RepoAuth == nil {
		return ""
	}
	h, err := m.o.RepoAuth.FetchHeader(ctx, ref)
	if err != nil {
		m.o.Log.Info("repository cache: fetching without credentials", "repository", ref, "err", err)
		return ""
	}
	return h
}

// SetContainer records the step container currently running.
func (m *Manager) SetContainer(ctx context.Context, sessionID, containerID string) error {
	row, err := m.o.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	row.ContainerID = containerID
	return m.o.Store.UpdateSession(ctx, row)
}

// FinishRun stops the run session and, unless keep, removes its
// worktrees and scratch workspace.
func (m *Manager) FinishRun(ctx context.Context, sessionID string, keep bool) error {
	row, err := m.o.Store.GetSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if row.Kind != KindRun {
		return fmt.Errorf("session %s is not a run session", sessionID)
	}
	if !keep {
		repos, err := m.o.Store.ListSessionRepos(ctx, sessionID)
		if err != nil {
			return err
		}
		for _, r := range repos {
			cache := filepath.Join(m.layout.Repos(), repoKey(r.Ref)+".git")
			if err := removeWorktree(ctx, cache, r.Path); err != nil {
				m.o.Log.Warn("remove run worktree", "path", r.Path, "err", err)
			}
		}
		if err := os.RemoveAll(filepath.Join(m.layout.Runs(), row.RunID)); err != nil {
			return err
		}
	}
	// Agent-step sessions the engine could not finish (a crash between an
	// attempt and its cleanup) end with the run.
	steps, err := m.o.Store.ListSessions(ctx, store.SessionFilter{Kind: KindStep})
	if err != nil {
		return err
	}
	for _, s := range steps {
		if s.RunID == row.RunID {
			if err := m.FinishAgentStep(ctx, s.ID); err != nil {
				m.o.Log.Warn("finish agent-step session", "session", s.ID, "err", err)
			}
		}
	}
	row.Status, row.ContainerID = StatusStopped, ""
	return m.o.Store.UpdateSession(ctx, row)
}

var _ RunSessions = (*Manager)(nil)
