package memory

import (
	"context"

	"icaro/internal/project"
)

// ProjectIDForPath returns the stable project id for a directory (see
// project.IDForPath). Session code derives project ids the same way, so
// memory scope lines up with sessions (see docs/memory.md).
func ProjectIDForPath(path string) (string, error) { return project.IDForPath(path) }

// ProjectIDForRoot hashes an already-resolved project root.
func ProjectIDForRoot(root string) string { return project.IDForRoot(root) }

// ProjectRoot resolves the directory a project id is derived from.
func ProjectRoot(path string) (string, error) { return project.Root(path) }

// GitTopLevel returns the worktree root containing path, or path itself.
func GitTopLevel(path string) string { return project.TopLevel(path) }

// GitBranch returns the current branch of the worktree at path, or "".
func GitBranch(path string) string { return project.Branch(path) }

// git runs the git binary in dir with the repository's own programs
// (fsmonitor, hooks) disabled; see project.Git.
func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return project.Git(ctx, dir, args...)
}
