package session

import "icaro/internal/project"

// ProjectIDForRoot is the stable project id for a repository's main
// worktree root (see project.IDForRoot).
func ProjectIDForRoot(root string) string { return project.IDForRoot(root) }
