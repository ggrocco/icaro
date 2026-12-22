package apiclient

// The API's string enums. The daemon defines them in its domain packages;
// the client keeps its own copy so that it links none of them, and
// TestWireMatchesDomain in internal/api fails when the two drift apart.

// Run statuses (Run.Status).
const (
	RunQueued    = "queued"
	RunRunning   = "running"
	RunWaiting   = "waiting"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunCancelled = "cancelled"
)

// Terminal reports whether a run status is final.
func Terminal(status string) bool {
	switch status {
	case RunSucceeded, RunFailed, RunCancelled:
		return true
	}
	return false
}

// Workflow statuses (Workflow.Status).
const (
	WorkflowActive   = "active"
	WorkflowDisabled = "disabled"
	WorkflowDraft    = "draft"
)

// Preview statuses (PreviewInstance.Status).
const (
	PreviewPending = "pending"
	PreviewRunning = "running"
	PreviewBlocked = "blocked"
	PreviewError   = "error"
	PreviewStopped = "stopped"
)

// Session statuses (Session.Status).
const (
	SessionCreating = "creating"
	SessionRunning  = "running"
	SessionQueued   = "queued"
	SessionStopped  = "stopped"
	SessionOrphaned = "orphaned"
	SessionError    = "error"
)

// Chat message roles (ChatMessage.Role).
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// Chat turn statuses (ChatMessage.Status and status entries).
const (
	TurnQueued       = "queued"
	TurnRunning      = "running"
	TurnDone         = "done"
	TurnError        = "error"
	TurnCancelled    = "cancelled"
	TurnInterrupted  = "interrupted"
	TurnRateLimited  = "rate_limited"
	TurnAuthRequired = "auth_required"
)

// Chat event-log entry types (the "type" of a chat stream entry).
const (
	EntryMessage  = "message"
	EntryStatus   = "status"
	EntryEvent    = "event"
	EntryDraft    = "draft"
	EntryApproval = "approval"
	EntryMemory   = "memory"
)

// Agent stream event kinds (StreamEvent.Kind).
const (
	KindSession      = "session"
	KindText         = "text"
	KindToolCall     = "tool_call"
	KindToolResult   = "tool_result"
	KindUsage        = "usage"
	KindRateLimited  = "rate_limited"
	KindAuthRequired = "auth_required"
	KindError        = "error"
	KindDone         = "done"
)

// API token scopes.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
	ScopeAdmin = "admin"
)

// Memory origins (WriteMemoryRequest.Origin).
const OriginCLI = "cli"

// ImportFormats are the export formats `memory import` reads.
var ImportFormats = []string{"ai-memory", "graphify"}

// Workflow trigger types.
const TriggerCron = "cron"

// RunQuery filters ListRunsQuery; empty fields do not filter.
type RunQuery struct {
	Workflow, Status, Root, Key string
	Limit                       int
}

// Bot statuses (Bot.Status).
const (
	BotActive   = "active"
	BotPaused   = "paused"
	BotArchived = "archived"
)

// Computer statuses (BotComputer.Status, ADR 0053).
const (
	ComputerStopped  = "stopped"
	ComputerStarting = "starting"
	ComputerRunning  = "running"
)

// Takeover statuses and outcomes (Takeover.Status, Takeover.Outcome,
// ADR 0056).
const (
	TakeoverRequested = "requested"
	TakeoverActive    = "active"
	TakeoverEnded     = "ended"
	TakeoverReturned  = "returned"
	TakeoverCancelled = "cancelled"
	TakeoverExpired   = "expired"
)

// Bot delivery statuses (BotDelivery.Status), thread values and message
// roles (ADR 0052).
const (
	DeliveryQueued      = "queued"
	DeliveryStarting    = "starting"
	DeliveryRunning     = "running"
	DeliveryCompleted   = "completed"
	DeliveryFailed      = "failed"
	DeliveryInterrupted = "interrupted"
	DeliveryCancelled   = "cancelled"
	DeliveryWaiting     = "waiting"

	BotThreadMain   = "main"
	BotThreadTask   = "task"
	BotThreadClosed = "closed"
	BotNewThread    = "new"

	BotMessageReply = "reply"

	// Origin kinds (BotDeliveryFilter.Origins): whose text a message is.
	BotOriginPerson   = "person"
	BotOriginBot      = "bot"
	BotOriginWorkflow = "workflow"
)

// DeliveryEnded reports whether a delivery's status is final: it will not
// run (again).
func DeliveryEnded(status string) bool {
	switch status {
	case DeliveryCompleted, DeliveryFailed, DeliveryInterrupted, DeliveryCancelled:
		return true
	}
	return false
}

// Vault entry kinds (VaultInfo.Kind).
const (
	VaultLogin = "login"
	VaultToken = "token"
	VaultNote  = "note"
)

// VaultKinds are the vault entry kinds, in the order the daemon lists them.
var VaultKinds = []string{VaultLogin, VaultToken, VaultNote}

// Update install modes (UpdateInstall.Mode).
const (
	UpdateModeSelf           = "self"
	UpdateModePackageManager = "package_manager"
	UpdateModeUnsupported    = "unsupported"
)

// Update install outcomes (UpdateInstallRecord.Outcome).
const (
	UpdateInstalled  = "installed"
	UpdateRolledBack = "rolled_back"
	UpdateFailed     = "failed"
)
