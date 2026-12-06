package apiclient

import (
	"time"
)

// MemoryImportReport summarizes an import.
// It mirrors the JSON of memory.ImportReport.
type MemoryImportReport struct {
	Format    string `json:"format"`
	Imported  int    `json:"imported"`
	Unchanged int    `json:"unchanged"`
	Edges     int    `json:"edges"`
}

// MemoryIngestReport summarizes an ingest pass.
// It mirrors the JSON of memory.IngestReport.
type MemoryIngestReport struct {
	Root      string `json:"root"`
	Files     int    `json:"files"`
	Symbols   int    `json:"symbols"`
	ADRs      int    `json:"adrs"`
	Commits   int    `json:"commits"`
	Unchanged int    `json:"unchanged"`
	Removed   int    `json:"removed"`
	Skipped   int    `json:"skipped"`
	// Excluded counts files left out because they may hold secrets: dotfiles,
	// key material and files git ignores.
	Excluded int `json:"excluded"`
}

// Memory is the API view of a memory.
// It mirrors the JSON of memory.Memory.
type Memory struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Title      string         `json:"title"`
	Body       string         `json:"body,omitempty"`
	Truncated  bool           `json:"truncated,omitempty"`
	Source     string         `json:"source"`
	SourceLine int            `json:"source_line,omitempty"`
	Link       string         `json:"link"`
	Scope      MemoryScope    `json:"scope"`
	Origin     string         `json:"origin"`
	Status     string         `json:"status,omitempty"`
	AcceptedBy string         `json:"accepted_by,omitempty"`
	AcceptedAt *time.Time     `json:"accepted_at,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	ExpiresAt  *time.Time     `json:"expires_at,omitempty"`
	Score      float64        `json:"score,omitempty"`
	// SupersededBy lists the live memories that supersede this one, oldest
	// first. Set by provenance and by a query with IncludeSuperseded.
	SupersededBy []string `json:"superseded_by,omitempty"`
}

// MemoryProvenance is the full record of one memory.
// It mirrors the JSON of memory.Provenance.
type MemoryProvenance struct {
	Memory
	ContentHash string       `json:"content_hash,omitempty"`
	Edges       []MemoryEdge `json:"edges"`
}

// MemoryQueryResponse is the memory_query result: every memory carries its
// source, timestamp and scope.
// It mirrors the JSON of memory.QueryResponse.
type MemoryQueryResponse struct {
	Scope     MemoryScope `json:"scope"`
	Count     int         `json:"count"`
	Results   []*Memory   `json:"results"`
	Timestamp time.Time   `json:"timestamp"`
}

// AcceptHandoffRequest is the body of POST /api/v1/memory/{id}/accept.
// It mirrors the JSON of memory.RESTAccept.
type AcceptHandoffRequest struct {
	Project   string `json:"project"`
	Agent     string `json:"agent,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// ImportMemoryRequest is the body of POST /api/v1/memory/import.
// It mirrors the JSON of memory.RESTImport.
type ImportMemoryRequest struct {
	Project string `json:"project"`
	Format  string `json:"format"`
	Data    string `json:"data"`
}

// IngestMemoryRequest is the body of POST /api/v1/memory/ingest. Project
// defaults to the id derived from Path.
// It mirrors the JSON of memory.RESTIngest.
type IngestMemoryRequest struct {
	Project string `json:"project,omitempty"`
	Path    string `json:"path"`
	Commits int    `json:"commits,omitempty"`
}

// WriteMemoryRequest is the body of POST /api/v1/memory.
// It mirrors the JSON of memory.RESTWrite.
type WriteMemoryRequest struct {
	Project    string         `json:"project"`
	Branch     string         `json:"branch,omitempty"`
	Worktree   string         `json:"worktree,omitempty"`
	Agent      string         `json:"agent,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	Origin     string         `json:"origin,omitempty"`
	Kind       string         `json:"kind"`
	Title      string         `json:"title"`
	Body       string         `json:"body,omitempty"`
	Source     string         `json:"source,omitempty"`
	SourceLine int            `json:"source_line,omitempty"`
	TTLSeconds int64          `json:"ttl_seconds,omitempty"`
	Supersedes string         `json:"supersedes,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

// MemoryScope is who reads or writes. ProjectID is mandatory.
// It mirrors the JSON of memory.Scope.
type MemoryScope struct {
	ProjectID string `json:"project_id"`
	Branch    string `json:"branch,omitempty"`
	Worktree  string `json:"worktree,omitempty"`
	Agent     string `json:"agent,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// MemoryEdge is an outgoing link of a memory.
// It mirrors the JSON of memory.Edge.
type MemoryEdge struct {
	To   string `json:"to"`
	Kind string `json:"kind"`
}
