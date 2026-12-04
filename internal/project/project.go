// Package project derives a project's identity from a path: the root of the
// git repository that contains it, and the stable id hashed from that root.
// The daemon (sessions, memory) and its clients (the CLI, the MCP bridge)
// must agree on the id, so it is computed here and nowhere else. It imports
// no other icaro package (ADR 0043).
package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// IDForPath returns the stable project id for a directory: the id of the
// git repository that contains it (its main worktree, so every worktree of
// one repository shares a project), or of the directory itself when it is
// not in a repository. The id is "p_" plus 16 hex chars of the SHA-256 of
// the cleaned absolute, symlink-resolved path.
func IDForPath(path string) (string, error) {
	root, err := Root(path)
	if err != nil {
		return "", err
	}
	return IDForRoot(root), nil
}

// IDForRoot is the stable project id for an already-resolved project root.
// Sessions, memory and the MCP bridge all derive scope from it, so `icaro
// mcp` on the host and an agent inside a session of the same repository
// share one memory scope (ADR 0004).
func IDForRoot(root string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return "p_" + hex.EncodeToString(sum[:8])
}

// Root resolves the directory a project id is derived from.
func Root(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// --git-common-dir is shared by all worktrees of a repository.
	out, err := Git(ctx, abs, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return abs, nil
	}
	common := strings.TrimSpace(string(out))
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common), nil
	}
	// A bare repository or a separate git dir: the git dir names the project.
	return common, nil
}

// TopLevel returns the worktree root containing path, or path itself.
func TopLevel(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := Git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		abs, _ := filepath.Abs(path)
		return abs
	}
	return strings.TrimSpace(string(out))
}

// Branch returns the current branch of the worktree at path, or "".
func Branch(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := Git(ctx, path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	b := strings.TrimSpace(string(out))
	if b == "HEAD" {
		return ""
	}
	return b
}

// Git runs the git binary in dir. Arguments are passed as argv (no shell).
// dir may be a session worktree an agent wrote to, so the repository's
// config cannot make git run a program: no fsmonitor, no hooks.
func Git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	argv := append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-C", dir}, args...)
	return exec.CommandContext(ctx, "git", argv...).Output() //nolint:gosec // fixed binary, argv without a shell
}
