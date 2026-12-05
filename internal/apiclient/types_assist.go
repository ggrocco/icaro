package apiclient

import (
	"encoding/json"
	"time"
)

// ChatApproval is a gated call.
// It mirrors the JSON of assist.ApprovalInfo.
type ChatApproval struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	Request   json.RawMessage `json:"request"`
	Decision  string          `json:"decision,omitempty"`
	Actor     string          `json:"actor,omitempty"`
	Result    string          `json:"result,omitempty"`
	Error     string          `json:"error,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	ExpiresAt time.Time       `json:"expires_at"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
}

// ChatDetail is a chat with its messages, draft and pending approvals.
// It mirrors the JSON of assist.ChatDetail.
type ChatDetail struct {
	ChatInfo
	Messages  []ChatMessage  `json:"messages"`
	Draft     *ChatDraft     `json:"draft,omitempty"`
	Approvals []ChatApproval `json:"approvals"`
	// LogSize is where a client following the chat's events starts.
	LogSize int64 `json:"log_size"`
}

// ChatInfo is a chat as clients see it.
// It mirrors the JSON of assist.ChatInfo.
type ChatInfo struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	Profile       string    `json:"profile"`
	Agent         string    `json:"agent"`
	ProjectID     string    `json:"project_id,omitempty"`
	Workflow      string    `json:"workflow,omitempty"`
	SessionID     string    `json:"session_id,omitempty"`
	SessionStatus string    `json:"session_status,omitempty"`
	CreatedBy     string    `json:"created_by,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ChatMemories are the memories a chat started with and the ones it left.
// It mirrors the JSON of assist.ChatMemories.
type ChatMemories struct {
	Used     []ChatMemoryRef `json:"used"`
	Produced []*Memory       `json:"produced"`
	Job      *ChatDistill    `json:"job,omitempty"`
}

// CreateChatRequest starts a chat.
// It mirrors the JSON of assist.CreateRequest.
type CreateChatRequest struct {
	Title string `json:"title,omitempty"`
	// Workflow seeds the draft with that workflow's current YAML.
	Workflow string `json:"workflow,omitempty"`
	// YAML seeds the draft directly (an editor's unsaved document).
	YAML      string `json:"yaml,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

// ChatMessage is one message.
// It mirrors the JSON of assist.MessageInfo.
type ChatMessage struct {
	ID     string     `json:"id"`
	Seq    int        `json:"seq"`
	Role   string     `json:"role"`
	Text   string     `json:"text"`
	Status string     `json:"status"`
	Error  string     `json:"error,omitempty"`
	Usage  *ChatUsage `json:"usage,omitempty"`
	// CostUSD is the CLI's own estimate, shown only for API-key (inject)
	// profiles; a subscription turn shows tokens only.
	CostUSD    *float64   `json:"cost_usd,omitempty"`
	ResetAt    *time.Time `json:"reset_at,omitempty"`
	LogOffset  int64      `json:"log_offset"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// AssistantStats compares chats that started with notes from earlier chats with
// chats that did not (ADR 0036).
// It mirrors the JSON of assist.Stats.
type AssistantStats struct {
	WithMemory    AssistantStatsGroup `json:"with_memory"`
	WithoutMemory AssistantStatsGroup `json:"without_memory"`
}

// StreamEvent is one normalized chat event.
// It mirrors the JSON of assist/stream.Event.
type StreamEvent struct {
	Kind string `json:"kind"`
	// Text is assistant text, or an error or limit message.
	Text string `json:"text,omitempty"`
	// ConversationID is the CLI's id for resuming (KindSession).
	ConversationID string `json:"conversation_id,omitempty"`
	// ToolID pairs a call with its result.
	ToolID string `json:"tool_id,omitempty"`
	// Server and Tool name the MCP server and tool.
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`
	// Args are the call's arguments (valid JSON, capped).
	Args json.RawMessage `json:"args,omitempty"`
	// Result is the tool result's text (capped).
	Result  string       `json:"result,omitempty"`
	IsError bool         `json:"is_error,omitempty"`
	Usage   *StreamUsage `json:"usage,omitempty"`
	// ResetAt is when a rate limit ends, when the CLI says.
	ResetAt *time.Time `json:"reset_at,omitempty"`
}

// ChatDraft is the chat's draft.
// It mirrors the JSON of assist.DraftInfo.
type ChatDraft struct {
	YAML      string          `json:"yaml"`
	Issues    json.RawMessage `json:"issues"`
	Source    string          `json:"source"`
	Version   int             `json:"version"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// ChatMemoryRef names a memory in the log.
// It mirrors the JSON of assist.MemoryRef.
type ChatMemoryRef struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// ChatDistill is a chat's distill job as clients see it.
// It mirrors the JSON of assist.DistillInfo.
type ChatDistill struct {
	Status   string `json:"status"`
	Stage2   string `json:"stage2,omitempty"`
	Memories int    `json:"memories"`
	Error    string `json:"error,omitempty"`
}

// ChatUsage is a turn's token count.
// It mirrors the JSON of assist.Usage.
type ChatUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
}

// AssistantStatsGroup aggregates the chats that did or did not start with memory.
// It mirrors the JSON of assist.StatsGroup.
type AssistantStatsGroup struct {
	Chats int `json:"chats"`
	// Converged counts chats whose drafts reached a clean validation;
	// AvgValidations is the mean number of checks it took them.
	Converged      int     `json:"converged"`
	AvgValidations float64 `json:"avg_validations"`
	// Saved counts chats that saved a version; AvgTurnsToSave and
	// MedianSecondsToSave describe how fast.
	Saved               int     `json:"saved"`
	AvgTurnsToSave      float64 `json:"avg_turns_to_save"`
	MedianSecondsToSave int     `json:"median_seconds_to_save"`
	Proposals           int     `json:"proposals"`
	// AcceptRate is saves per proposal.
	AcceptRate float64 `json:"accept_rate"`
}

// StreamUsage is a turn's token count, from the CLI's own usage fields.
// It mirrors the JSON of assist/stream.Usage.
type StreamUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
	// CostUSD is the CLI's own figure; it is only meaningful for API-key
	// (inject) profiles and is an estimate even there.
	CostUSD float64 `json:"cost_usd,omitempty"`
}
