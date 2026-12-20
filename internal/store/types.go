package store

import "time"

// Workflow statuses.
const (
	WorkflowActive   = "active"
	WorkflowDisabled = "disabled"
	WorkflowDraft    = "draft"
)

// Run statuses.
const (
	RunQueued  = "queued"
	RunRunning = "running"
	// RunWaiting is a run parked on approval or wait steps (ADR 0030): it
	// holds no engine slot until it is due (WakeAt) or decided.
	RunWaiting   = "waiting"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunCancelled = "cancelled"
)

// Step statuses.
const (
	StepPending = "pending"
	StepRunning = "running"
	// StepWaiting is an approval or wait step that has started waiting.
	StepWaiting   = "waiting"
	StepSucceeded = "succeeded"
	StepFailed    = "failed"
	StepSkipped   = "skipped"
	StepCancelled = "cancelled"
)

// Token scopes, ordered by privilege.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
	ScopeAdmin = "admin"
)

// Workflow is a stored workflow definition at its current version.
type Workflow struct {
	ID              string
	Name            string
	Version         int
	Status          string
	SpecYAML        string
	SpecJSON        string
	WebhookToken    string
	WebhookSecretCT []byte
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// WorkflowVersion is one historical definition.
type WorkflowVersion struct {
	WorkflowID string
	Version    int
	SpecYAML   string
	Actor      string
	CreatedAt  time.Time
}

// Run is one execution of a workflow version.
type Run struct {
	ID              string
	WorkflowID      string
	WorkflowName    string
	WorkflowVersion int
	Status          string
	TriggerKind     string
	// TriggerJSON is the normalized ${{ trigger.* }} payload.
	TriggerJSON       string
	RootRunID         string
	ParentRunID       string
	Depth             int
	RerunOf           string
	LibraryHash       string
	ClaimedBy         string
	ClaimedAt         *time.Time
	HeartbeatAt       *time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
	CancelRequestedAt *time.Time
	Error             string
	CreatedAt         time.Time
	// IdempotencyKey deduplicates enqueues (webhook deliveries, cron fires).
	IdempotencyKey string
	// Concurrency is the workflow's policy, copied at enqueue time.
	Concurrency string
	SessionID   string
	DeliveryID  string
	Actor       string
	// WakeAt is when the engine next looks at a waiting run; nil waits for
	// a decision only.
	WakeAt *time.Time
	// OutputsJSON are the workflow outputs a succeeded run produced
	// (ADR 0038), "{}" otherwise.
	OutputsJSON string
	// ConcurrencyKey is the workflow's concurrency_key, rendered at
	// enqueue (ADR 0062): the policy, and RunsPerKey, apply among runs
	// with the same key. Empty means the whole workflow.
	ConcurrencyKey string
	// RunsPerKey caps the runs one key starts within RunsPerKeyWindow;
	// zero is no cap. It is read by the enqueue and not stored.
	RunsPerKey int
}

// StepRun is the persisted state of one step of a run, keyed by step id.
type StepRun struct {
	RunID       string
	StepID      string
	Idx         int // position in the plan's topological order
	Kind        string
	Status      string
	Attempt     int
	SessionID   string
	ContainerID string
	ExitCode    *int
	OutputsJSON string
	LogPath     string
	LogSize     int64
	LogLines    int64
	StartedAt   *time.Time
	FinishedAt  *time.Time
	Error       string
	// Agent steps (ADR 0037): the profile, the image digest pinned for the
	// run, and the token usage the agent's stream reported.
	Profile     string
	ImageDigest string
	Usage       StepUsage
	// ChildRunID and ChildVersion are the run a call step started for its
	// latest attempt and the called workflow's version (ADR 0038).
	ChildRunID   string
	ChildVersion int
	// BotDeliveryID is the delivery a bot step posted for its latest
	// attempt (ADR 0052).
	BotDeliveryID string
	// RecoveriesJSON lists the step run's recoveries (ADR 0062), a JSON
	// array the engine owns; "[]" when there were none.
	RecoveriesJSON string
}

// StepUsage is an agent step's token count; CostMicro is the CLI's own
// estimate in millionths of a dollar. It is stored for every profile but
// shown only for profiles that inject an API key (ADR 0022).
type StepUsage struct {
	Input, Output, CacheRead, CacheWrite, CostMicro int64
}

// LogChunk indexes a step attempt's log file: after flush Seq the file
// was FileOffset bytes long and held LineCount lines.
type LogChunk struct {
	RunID      string
	StepID     string
	Attempt    int
	Seq        int
	FileOffset int64
	LineCount  int64
	CreatedAt  time.Time
}

// APIToken is a bearer token record (hash only).
type APIToken struct {
	ID         string
	Name       string
	TokenHash  string
	Scope      string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// RunFilter narrows ListRuns.
type RunFilter struct {
	WorkflowID string
	Status     string
	// RootRunID lists one run tree (ADR 0038): the root and every run
	// that shares it.
	RootRunID string
	// ConcurrencyKey lists the runs of one key (ADR 0062).
	ConcurrencyKey string
	Limit          int
}

// Approval decisions (ADR 0030).
const (
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	ApprovalExpired  = "expired" // the step's deadline passed undecided
)

// Approval is the state of one approval step of a run: the message the
// approver sees and, once made, the decision.
type Approval struct {
	RunID     string
	StepID    string
	Message   string
	Decision  string // "" while pending
	Actor     string
	Comment   string
	CreatedAt time.Time
	DecidedAt *time.Time
}

// Await step states (ADR 0032). A row leaves AwaitWaiting only by
// compare-and-set, so the first resolution is final.
const (
	AwaitWaiting   = "waiting"
	AwaitMatched   = "matched"   // an event (or a person) resolved it
	AwaitExpired   = "expired"   // the deadline passed first
	AwaitCancelled = "cancelled" // the run was cancelled, replaced or deleted
)

// StepAwait is the state of one await step of a run: the event it waits
// for, the key rendered when it started, its deadline and, once resolved,
// the delivery ("manual:<id>" for a person), the payload and the actor.
type StepAwait struct {
	RunID       string
	StepID      string
	Integration string
	Event       string
	Workflow    string // the run's workflow; generic webhook events correlate only with it
	Key         string
	Match       string // the step's match expression over event.*
	Filter      string // the step's filter, "" for none
	State       string
	Deadline    time.Time
	DeliveryID  string
	PayloadJSON string
	Actor       string
	CreatedAt   time.Time
	DecidedAt   *time.Time
}

// DeliveryEvent is one normalized event a verified delivery matched, kept
// so an await step that starts later can look back for it.
type DeliveryEvent struct {
	DeliveryID  string
	Seq         int
	Integration string
	Event       string
	Workflow    string // the generic webhook token's workflow, "" otherwise
	PayloadJSON string
	ReceivedAt  time.Time
}
