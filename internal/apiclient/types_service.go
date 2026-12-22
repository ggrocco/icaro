package apiclient

import (
	"encoding/json"
	"icaro/internal/workflow/issue"
)

// Run is the API view of a run.
// It mirrors the JSON of service.RunInfo.
type Run struct {
	ID             string          `json:"id"`
	Workflow       string          `json:"workflow"`
	Version        int             `json:"version"`
	Status         string          `json:"status"`
	TriggerKind    string          `json:"trigger_kind"`
	Trigger        json.RawMessage `json:"trigger"`
	Concurrency    string          `json:"concurrency"`
	ConcurrencyKey string          `json:"concurrency_key,omitempty"`
	SessionID      string          `json:"session_id,omitempty"`
	DeliveryID     string          `json:"delivery_id,omitempty"`
	Actor          string          `json:"actor,omitempty"`
	RootRunID      string          `json:"root_run_id"`
	ParentRunID    string          `json:"parent_run_id,omitempty"`
	// Depth is how many calls deep the run is (0: a root, ADR 0038), and
	// Outputs its workflow outputs once it succeeded.
	Depth      int             `json:"depth"`
	Outputs    json.RawMessage `json:"outputs"`
	RerunOf    string          `json:"rerun_of,omitempty"`
	Error      string          `json:"error,omitempty"`
	CreatedAt  string          `json:"created_at"`
	StartedAt  *string         `json:"started_at,omitempty"`
	FinishedAt *string         `json:"finished_at,omitempty"`
	Steps      []Step          `json:"steps,omitempty"`
	// Checks are the commit checks the run reports (ADR 0061).
	Checks []RunCheck `json:"checks,omitempty"`
}

// RunCheck is a run's commit check (ADR 0061): where it reports, the last
// state the provider accepted ("" before the first), why it reports
// nothing (Off), and the last failed report.
// It mirrors the JSON of service.CheckInfo.
type RunCheck struct {
	Integration  string  `json:"integration"`
	Reporter     string  `json:"reporter"`
	Name         string  `json:"name"`
	Step         string  `json:"step,omitempty"`
	State        string  `json:"state"`
	Off          string  `json:"off,omitempty"`
	Note         string  `json:"note,omitempty"`
	URL          string  `json:"url,omitempty"`
	Error        string  `json:"error,omitempty"`
	FailingSince *string `json:"failing_since,omitempty"`
	Attempts     int     `json:"attempts,omitempty"`
	UpdatedAt    string  `json:"updated_at"`
}

// UILink is a sign-in link to the web UI (POST /api/v1/ui/link).
type UILink struct {
	URL     string `json:"url"`
	BaseURL string `json:"base_url"`
	// Expires is how long the link is valid, in seconds; zero when
	// Trusted, because the loopback UI needs no sign-in (ADR 0034).
	Expires int  `json:"expires_in_seconds,omitempty"`
	Trusted bool `json:"trusted,omitempty"`
	// Accounts is set under auth.mode accounts (ADR 0062): people sign in
	// as users, with a passkey or a login code plus TOTP.
	Accounts bool `json:"accounts,omitempty"`
}

// UIPrincipal is who a browser session belongs to.
// It mirrors the JSON of service.UIPrincipal.
type UIPrincipal struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	// Local is set for the trusted loopback UI (ADR 0034), which has no
	// session to sign out of.
	Local bool `json:"local,omitempty"`
}

// WorkflowVersion is one historical version.
// It mirrors the JSON of service.VersionInfo.
type WorkflowVersion struct {
	Version   int    `json:"version"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"created_at"`
	YAML      string `json:"yaml,omitempty"`
}

// Workflow is the API view of a workflow.
// It mirrors the JSON of service.WorkflowInfo.
type Workflow struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Version     int           `json:"version"`
	Status      string        `json:"status"`
	Concurrency string        `json:"concurrency"`
	Triggers    []TriggerSpec `json:"triggers,omitempty"`
	Steps       []string      `json:"steps"`
	// TriggerFields are the trigger.* keys the workflow reads; manual
	// runs must supply the required ones.
	TriggerFields TriggerFields `json:"trigger_fields"`
	// Callable is true when the workflow has a call trigger; Outputs are
	// its workflow output names, and Callers the workflows that call it
	// (ADR 0038, on a single workflow only).
	Callable bool     `json:"callable"`
	Outputs  []string `json:"outputs"`
	Callers  []string `json:"callers,omitempty"`
	// Warnings are what ApplyWorkflow found valid but worth a second
	// look, such as the callers the new version breaks (ADR 0038).
	Warnings  issue.Issues    `json:"warnings,omitempty"`
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
	YAML      string          `json:"yaml,omitempty"`
	Spec      json.RawMessage `json:"spec,omitempty"`
}

// Step is the API view of a step of a run.
// It mirrors the JSON of service.StepInfo.
type Step struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Needs      []string        `json:"needs"`
	Status     string          `json:"status"`
	Attempt    int             `json:"attempt"`
	ExitCode   *int            `json:"exit_code,omitempty"`
	Outputs    json.RawMessage `json:"outputs"`
	Error      string          `json:"error,omitempty"`
	LogSize    int64           `json:"log_size"`
	StartedAt  *string         `json:"started_at,omitempty"`
	FinishedAt *string         `json:"finished_at,omitempty"`
	Approval   *StepApproval   `json:"approval,omitempty"`
	Agent      *AgentStep      `json:"agent,omitempty"`
	Call       *CallStep       `json:"call,omitempty"`
	Await      *StepAwait      `json:"await,omitempty"`
	Bot        *BotStep        `json:"bot,omitempty"`
	Finally    bool            `json:"finally,omitempty"`
	Recoveries []Recovery      `json:"recoveries,omitempty"`
}

// Recovery is one recovery of a step (ADR 0063): the failed attempt an
// agent read, its decision (retry or fail) and note, and why the
// recovery itself failed, if it did.
type Recovery struct {
	Attempt    int    `json:"attempt"`
	Decision   string `json:"decision"`
	Note       string `json:"note,omitempty"`
	Error      string `json:"error,omitempty"`
	At         string `json:"at"`
	LogAttempt int    `json:"log_attempt,omitempty"`
}

// TriggerFields lists referenced trigger payload keys.
// It mirrors the JSON of service.TriggerFields.
type TriggerFields struct {
	Required []string `json:"required"`
	Optional []string `json:"optional"`
}

// StepApproval is the API view of an approval step's request and decision.
// Decision is empty while it waits; Deadline is when an undecided
// approval expires (none: it waits until decided or cancelled).
// It mirrors the JSON of service.ApprovalInfo.
type StepApproval struct {
	Message   string  `json:"message"`
	Decision  string  `json:"decision,omitempty"`
	Actor     string  `json:"actor,omitempty"`
	Comment   string  `json:"comment,omitempty"`
	DecidedAt *string `json:"decided_at,omitempty"`
	Deadline  *string `json:"deadline,omitempty"`
}

// AgentStep is the API view of an agent step (ADR 0037): what ran it,
// what it was asked and what it used. Its final answer is outputs.result.
// It mirrors the JSON of service.AgentStepInfo.
type AgentStep struct {
	Profile     string         `json:"profile"`
	CLI         string         `json:"cli,omitempty"`
	ImageDigest string         `json:"image_digest,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
	Memory      bool           `json:"memory"`
	// Prompt is the rendered, secret-redacted prompt of the latest attempt.
	Prompt string     `json:"prompt,omitempty"`
	Usage  AgentUsage `json:"usage"`
}

// CallStep is the API view of a call step (ADR 0038): the workflow it
// calls and the child run of its latest attempt, with that run's status
// and the called version. Its outputs are the child's workflow outputs.
// It mirrors the JSON of service.CallStepInfo.
type CallStep struct {
	Workflow string `json:"workflow"`
	RunID    string `json:"run_id,omitempty"`
	Status   string `json:"status,omitempty"`
	Version  int    `json:"version,omitempty"`
}

// BotStep is the API view of a bot step (ADR 0052): the bot it messages
// and its thread key, and the delivery of its latest attempt with that
// delivery's status and thread. Its reply is outputs.reply.
// It mirrors the JSON of service.BotStepInfo.
type BotStep struct {
	Bot        string `json:"bot"`
	Thread     string `json:"thread,omitempty"`
	DeliveryID string `json:"delivery_id,omitempty"`
	Status     string `json:"status,omitempty"`
	ThreadID   string `json:"thread_id,omitempty"`
}

// StepAwait is the API view of an await step that started: the event it
// waits for, the key rendered when it started, its deadline, and how it
// ended (state matched, expired or cancelled) with the delivery
// ("manual:<id>" when resolved by hand) and who resolved it.
// It mirrors the JSON of service.AwaitInfo.
type StepAwait struct {
	Integration string  `json:"integration"`
	Event       string  `json:"event"`
	Key         string  `json:"key"`
	State       string  `json:"state"`
	Deadline    string  `json:"deadline"`
	DeliveryID  string  `json:"delivery_id,omitempty"`
	Actor       string  `json:"actor,omitempty"`
	DecidedAt   *string `json:"decided_at,omitempty"`
}

// AgentUsage is an agent step's token usage over its attempts.
// CostUSD is the CLI's own figure, an estimate, set only for inject
// (API-key) profiles.
// It mirrors the JSON of service.AgentUsageInfo.
type AgentUsage struct {
	Input      int64    `json:"input"`
	Output     int64    `json:"output"`
	CacheRead  int64    `json:"cache_read,omitempty"`
	CacheWrite int64    `json:"cache_write,omitempty"`
	CostUSD    *float64 `json:"cost_usd_estimate,omitempty"`
}
