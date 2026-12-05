package apiclient

import (
	"time"
)

// PreviewLint is the outcome of linting one worktree.
// It mirrors the JSON of preview.LintResult.
type PreviewLint struct {
	Path        string           `json:"path"`
	ComposeFile string           `json:"compose_file"`
	Findings    []PreviewFinding `json:"findings"`
	Blocked     []PreviewFinding `json:"blocked"`
}

// PreviewFinding is one blocked field in a compose file (03-security, compose
// lint). ID is stable so a user can allow exactly this finding, and it
// changes whenever what the finding allows changes (ADR 0018).
// It mirrors the JSON of preview.Finding.
type PreviewFinding struct {
	ID      string `json:"id"`
	Service string `json:"service,omitempty"`
	Field   string `json:"field"`
	Value   string `json:"value,omitempty"`
	Reason  string `json:"reason"`
}

// PreviewInstance is one worktree's preview.
// It mirrors the JSON of store.PreviewInstance.
type PreviewInstance struct {
	ID             string    `json:"id"`
	SessionID      string    `json:"session_id,omitempty"`
	ProjectID      string    `json:"project_id,omitempty"`
	WorktreePath   string    `json:"worktree_path"`
	ComposeFile    string    `json:"compose_file"`
	Slug           string    `json:"slug"`
	Hostname       string    `json:"hostname"`
	ComposeProject string    `json:"compose_project"`
	Service        string    `json:"service,omitempty"`
	Port           int       `json:"port,omitempty"`
	Status         string    `json:"status"`
	ConfigHash     string    `json:"config_hash,omitempty"`
	URL            string    `json:"url,omitempty"`
	Error          string    `json:"error,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
