package workflow

import (
	"context"
	"fmt"
	"strings"
)

// The types below are the blueprint workflow contract
// (blueprint/docs/schemas/workflow.schema.json). They replace the legacy
// Workflow/Step types above, which remain only until the Phase 2 engine
// lands.

// Spec is a workflow v1 document.
type Spec struct {
	Version     int    `json:"version" yaml:"version"`
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Concurrency string `json:"concurrency,omitempty" yaml:"concurrency,omitempty"`
	// ConcurrencyKey scopes the concurrency policy, and limits.runs_per_key,
	// to runs whose rendered key is equal (ADR 0063): a template over
	// trigger, env and workflow rendered at enqueue. Empty is the whole
	// workflow.
	ConcurrencyKey string `json:"concurrency_key,omitempty" yaml:"concurrency_key,omitempty"`
	// Limits are the workflow's own brakes (ADR 0063).
	Limits   *LimitsSpec       `json:"limits,omitempty" yaml:"limits,omitempty"`
	Env      map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	Triggers []TriggerSpec     `json:"triggers,omitempty" yaml:"triggers,omitempty"`
	// Outputs are the workflow's outputs (ADR 0038): expressions over its
	// steps, evaluated when a run succeeds, and the outputs of a call step
	// that calls it.
	Outputs map[string]string `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	// Checks report the run's status, and listed steps', to the commit it
	// is about (ADR 0061). The daemon publishes them outside the step
	// graph, so a failed or cancelled run still reports.
	Checks []CheckSpec `json:"checks,omitempty" yaml:"checks,omitempty"`
	Steps  []StepSpec  `json:"steps" yaml:"steps"`
	// Finally are steps that run once every step of the main graph is
	// final, whatever the outcome (ADR 0063): image and uses steps that
	// may need only each other and read run.status.
	Finally []StepSpec `json:"finally,omitempty" yaml:"finally,omitempty"`
}

// LimitsSpec are a workflow's brakes (ADR 0063).
type LimitsSpec struct {
	// RunsPerKey caps the runs one concurrency key starts in 24 hours;
	// zero is no cap. It needs a concurrency_key.
	RunsPerKey int `json:"runs_per_key,omitempty" yaml:"runs_per_key,omitempty"`
	// FinallyTimeout bounds the finally steps after a user cancel
	// (default 5m, at most 1h).
	FinallyTimeout string `json:"finally_timeout,omitempty" yaml:"finally_timeout,omitempty"`
}

// RecoverSpec makes an agent decide, when a step's last attempt fails,
// whether it is retried (ADR 0063). The agent runs in the run's
// workspace and writes {decision, note} to /icaro/output.json.
type RecoverSpec struct {
	// Profile is one of workflows.agent_profiles; empty means the first.
	Profile string `json:"profile,omitempty" yaml:"profile,omitempty"`
	// Prompt is added to the built-in instructions; a template over
	// steps, trigger, env, run and workflow, never secrets.
	Prompt string `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	// Max is how many recoveries one step run may have (1 to 3, default 1).
	Max int `json:"max,omitempty" yaml:"max,omitempty"`
}

// Recoveries is how many recoveries the step may have.
func (r *RecoverSpec) Recoveries() int {
	if r == nil {
		return 0
	}
	if r.Max <= 0 {
		return 1
	}
	return r.Max
}

// Recovery is one recovery of a step run (ADR 0063), as kept in
// step_runs.recoveries_json: the failed attempt the agent read, what it
// decided and why, and why the recovery itself failed, if it did (the
// decision is then fail).
type Recovery struct {
	Attempt  int    `json:"attempt"`
	Decision string `json:"decision"`
	Note     string `json:"note,omitempty"`
	Error    string `json:"error,omitempty"`
	At       string `json:"at"`
	// LogAttempt is the attempt number the recovery's log is kept under.
	LogAttempt int `json:"log_attempt,omitempty"`
}

// Recovery decisions an agent writes (ADR 0063).
const (
	RecoverRetry = "retry"
	RecoverFail  = "fail"
)

// CheckSpec is one commit check (ADR 0061), published through an
// integration's checks reporter.
type CheckSpec struct {
	Integration string `json:"integration" yaml:"integration"`
	// Reporter names the integration's reporter; empty is its default.
	Reporter string `json:"reporter,omitempty" yaml:"reporter,omitempty"`
	// Name labels the check on the provider; it is rendered when the run
	// starts. A step's check is named "<name> / <step id>".
	Name string `json:"name" yaml:"name"`
	// Target is what the reporter needs to find the commit (repository,
	// SHA, ...), rendered when the run starts from trigger, env, run and
	// workflow.
	Target map[string]any `json:"target" yaml:"target"`
	// Steps get a check of their own each.
	Steps []string `json:"steps,omitempty" yaml:"steps,omitempty"`
	// Summary is Markdown appended to the run's check when it ends; it may
	// read steps.*, and a step that did not run renders as empty.
	Summary string `json:"summary,omitempty" yaml:"summary,omitempty"`
	// Annotations is a template rendered when the run ends, over the
	// same names as Summary, giving a list of file annotations
	// ({path, start_line, end_line, level, title, message}). A reporter
	// that takes none drops them.
	Annotations string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	// Rerun lets the provider's Re-run button rerun the run (GitHub check
	// runs, which need the GitHub App).
	Rerun bool `json:"rerun,omitempty" yaml:"rerun,omitempty"`
}

// RootsCheck are the names a checks block's name and target may
// reference, and RootsCheckSummary the names its summary may: none is a
// secret, since all are sent to the provider and stored.
var (
	RootsCheck        = []string{"trigger", "env", "run", "workflow"}
	RootsCheckSummary = []string{"steps", "trigger", "env", "run", "workflow"}
)

// Concurrency policies (architecture §6).
const (
	ConcurrencyForbid  = "forbid"
	ConcurrencyQueue   = "queue"
	ConcurrencyReplace = "replace"
	ConcurrencyAllow   = "allow"
)

// TriggerSpec is either a builtin trigger (Type manual|cron) or an
// integration trigger (Integration + Event).
type TriggerSpec struct {
	Type        string `json:"type,omitempty" yaml:"type,omitempty"`
	Cron        string `json:"cron,omitempty" yaml:"cron,omitempty"`
	Integration string `json:"integration,omitempty" yaml:"integration,omitempty"`
	Event       string `json:"event,omitempty" yaml:"event,omitempty"`
	Filter      string `json:"filter,omitempty" yaml:"filter,omitempty"`
}

// Builtin trigger types. A workflow with a call trigger can be called by
// another workflow's call step (ADR 0038).
const (
	TriggerManual = "manual"
	TriggerCron   = "cron"
	TriggerCall   = "call"
)

// RepositoryRef selects a repository resolved once per (ref, revision).
type RepositoryRef struct {
	Ref      string `json:"ref" yaml:"ref"`
	Revision string `json:"revision,omitempty" yaml:"revision,omitempty"`
}

// StepSpec is one DAG node: exactly one of Image or Uses.
type StepSpec struct {
	ID         string            `json:"id" yaml:"id"`
	Image      string            `json:"image,omitempty" yaml:"image,omitempty"`
	Uses       string            `json:"uses,omitempty" yaml:"uses,omitempty"`
	Needs      []string          `json:"needs,omitempty" yaml:"needs,omitempty"`
	Repository *RepositoryRef    `json:"repository,omitempty" yaml:"repository,omitempty"`
	Timeout    string            `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Retry      int               `json:"retry,omitempty" yaml:"retry,omitempty"`
	Command    string            `json:"command,omitempty" yaml:"command,omitempty"`
	Env        map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	Input      map[string]any    `json:"input,omitempty" yaml:"input,omitempty"`
	Outputs    map[string]string `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	When       string            `json:"when,omitempty" yaml:"when,omitempty"`
	Approval   *ApprovalSpec     `json:"approval,omitempty" yaml:"approval,omitempty"`
	Wait       string            `json:"wait,omitempty" yaml:"wait,omitempty"`
	Agent      *AgentSpec        `json:"agent,omitempty" yaml:"agent,omitempty"`
	Call       *CallSpec         `json:"call,omitempty" yaml:"call,omitempty"`
	Await      *AwaitSpec        `json:"await,omitempty" yaml:"await,omitempty"`
	Bot        *BotSpec          `json:"bot,omitempty" yaml:"bot,omitempty"`
	// Recover asks an agent, when the step's last attempt fails, whether
	// to retry it (ADR 0063).
	Recover *RecoverSpec `json:"recover,omitempty" yaml:"recover,omitempty"`
	// GitHub gives an image step GitHub access through the injection
	// relay (ADR 0041): the container gets a placeholder, never a token.
	GitHub *GitHubSpec `json:"github,omitempty" yaml:"github,omitempty"`
}

// GitHubSpec is an image step's GitHub access (ADR 0041): the
// repositories it may reach and the permissions its installation token
// is minted with, within integrations.github.step_permissions.
type GitHubSpec struct {
	Repositories []string          `json:"repositories" yaml:"repositories"`
	Permissions  map[string]string `json:"permissions,omitempty" yaml:"permissions,omitempty"`
	// Push lists the branches a step with contents: write may push to
	// (ADR 0063 §7): branch names, each with at most one trailing "*".
	Push []string `json:"push,omitempty" yaml:"push,omitempty"`
}

// BotSpec posts a message to a bot and waits for its reply (ADR 0052).
// The run is parked meanwhile; the step's timeout, when set, is a
// deadline past which the delivery is cancelled.
type BotSpec struct {
	// Name is the bot's literal name.
	Name string `json:"name" yaml:"name"`
	// Thread, when set, continues the bot's open thread with the key
	// <workflow>/<thread>, or opens it, so a recurring job keeps one
	// conversation. Without it each attempt opens a new task thread.
	Thread string `json:"thread,omitempty" yaml:"thread,omitempty"`
	// Message is a template over steps, trigger, env, run and workflow.
	// The bot sees it as untrusted text.
	Message string `json:"message" yaml:"message"`
}

// BotOutputs are the outputs of a bot step: the bot's reply, how its
// delivery ended and the delivery's id.
var BotOutputs = []string{"delivery", "reply", "status"}

// CallSpec runs another workflow as a child run and waits for it
// (ADR 0038). Its outputs are the child's workflow outputs.
type CallSpec struct {
	// Workflow is the callee's literal name; it must have a call trigger.
	Workflow string `json:"workflow" yaml:"workflow"`
	// Input is the child run's trigger.* payload: it must cover exactly
	// the trigger fields the child reads, and cannot read secrets.
	Input map[string]any `json:"input,omitempty" yaml:"input,omitempty"`
}

// AgentSpec runs an agent profile's CLI headless as the step (ADR 0037).
// The operator lists the profiles agent steps may use in
// workflows.agent_profiles; the harness is the profile's agent.
type AgentSpec struct {
	// Profile is one of workflows.agent_profiles; empty means the first.
	Profile string `json:"profile,omitempty" yaml:"profile,omitempty"`
	// Prompt is a template over steps, trigger, env, run and workflow; it
	// is fed to the CLI on stdin.
	Prompt string `json:"prompt" yaml:"prompt"`
	// Params are the harness's declared knobs (model, max_turns, ...).
	Params map[string]any `json:"params,omitempty" yaml:"params,omitempty"`
	// Memory gives the step the memory MCP server (default true).
	Memory *bool `json:"memory,omitempty" yaml:"memory,omitempty"`
	// Untrusted are named texts from outside the workflow, such as an
	// issue's body (ADR 0063): templates with the prompt's roots, each
	// wrapped in the untrusted-data envelope and added after the prompt.
	Untrusted map[string]string `json:"untrusted,omitempty" yaml:"untrusted,omitempty"`
}

// MemoryOn reports whether the agent step gets the memory MCP server.
func (a *AgentSpec) MemoryOn() bool { return a.Memory == nil || *a.Memory }

// ResultOutput is the built-in output of an agent step: the agent's final
// answer from its event stream.
const ResultOutput = "result"

// ApprovalSpec makes a step wait for a person to approve or reject the run
// (ADR 0030). The step's timeout, when set, is the decision deadline.
type ApprovalSpec struct {
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

// AwaitSpec makes a step wait for a verified integration event (ADR
// 0032). Key is rendered once when the step starts; an event correlates
// when Match, evaluated over its normalized payload as event.*, equals
// the key, and Filter (if set) holds. The step's timeout is required and
// is the deadline.
type AwaitSpec struct {
	Integration string `json:"integration" yaml:"integration"`
	Event       string `json:"event" yaml:"event"`
	Key         string `json:"key" yaml:"key"`
	Match       string `json:"match" yaml:"match"`
	Filter      string `json:"filter,omitempty" yaml:"filter,omitempty"`
}

// Expression roots available to workflows (ADR 0009).
var (
	// RootsStep are the names a step's env/input/command/when may reference.
	RootsStep = []string{"steps", "trigger", "env", "secrets", "run", "workflow"}
	// RootsApproval are the names an approval message may reference: no
	// secrets, since the message is displayed.
	RootsApproval = []string{"steps", "trigger", "env", "run", "workflow"}
	// RootsPrompt are the names an agent step's prompt may reference: no
	// secrets, since the prompt is stored, displayed and sent to the
	// provider (ADR 0037).
	RootsPrompt = []string{"steps", "trigger", "env", "run", "workflow"}
	// RootsCall are the names a call step's input and the workflow's
	// outputs may reference: no secrets, since both are stored with runs
	// and shown wherever runs are (ADR 0038).
	RootsCall = []string{"steps", "trigger", "env", "run", "workflow"}
	// RootsBot are the names a bot step's message may reference: no
	// secrets, since the message is stored in the bot's thread, shown and
	// sent to the provider (ADR 0052).
	RootsBot = RootsPrompt
	// RootsFilter are the names a trigger filter may reference.
	RootsFilter = []string{"trigger"}
	// RootsAwaitKey are the names an await step's key may reference: no
	// secrets, since the rendered key is stored and shown.
	RootsAwaitKey = RootsApproval
	// RootsAwaitEvent are the names an await step's match and filter may
	// reference: the incoming event's normalized payload.
	RootsAwaitEvent = []string{"event"}
)

// ActionInfo describes an integration action for validation and for
// rendering forms (compiled from its manifest, ADR 0007).
type ActionInfo struct {
	Ref         string               `json:"ref"` // integration.action
	Description string               `json:"description,omitempty"`
	Inputs      map[string]InputInfo `json:"inputs"`
	Outputs     []string             `json:"outputs"`
	Hosts       []string             `json:"hosts"`
	// Writes says the action changes something on the provider: its
	// method is not GET or HEAD, or its GitHub App permissions write.
	Writes bool `json:"writes,omitempty"`
}

// InputInfo is one typed action input.
type InputInfo struct {
	Type        string `json:"type"` // string | number | boolean | object | array
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	Default     any    `json:"default,omitempty"`
}

// EventInfo describes an integration trigger event.
type EventInfo struct {
	Integration string   `json:"integration"`
	Event       string   `json:"event"`
	Description string   `json:"description,omitempty"`
	Fields      []string `json:"fields"` // normalized trigger.* payload keys
}

// Catalog resolves integration actions and events. Implemented by the
// integration package; a nil Catalog skips those checks.
type Catalog interface {
	Action(ref string) (ActionInfo, bool)
	Event(integration, event string) (EventInfo, bool)
	ActionRefs() []string
	EventNames(integration string) []string
	Integrations() []string
	// Reporter resolves an integration's checks reporter (ADR 0061); an
	// empty name is the integration's default reporter.
	Reporter(integration, name string) (ReporterInfo, bool)
	// Reporters lists an integration's reporters.
	Reporters(integration string) []string
}

// ReporterInfo describes an integration's checks reporter (ADR 0061).
type ReporterInfo struct {
	Integration string               `json:"integration"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Default     bool                 `json:"default,omitempty"`
	Target      map[string]InputInfo `json:"target"`
	// Fallback is the reporter a check uses when this one's credentials
	// are not configured.
	Fallback string `json:"fallback,omitempty"`
	// Annotations is the most file annotations the reporter sends for a
	// check; 0 sends none.
	Annotations int `json:"annotations,omitempty"`
	// Rerun says the provider can ask the daemon to rerun a run it
	// reported (GitHub check runs).
	Rerun bool `json:"rerun,omitempty"`
}

// ActionExecutor runs a `uses:` step in-process (integration package).
type ActionExecutor interface {
	Execute(ctx context.Context, ref string, input map[string]any) (outputs map[string]any, err error)
}

// SecretResolver resolves ${{ secrets.<name> }} for image steps. Values
// never reach logs: the engine registers them with the log redactor.
// Hosts returns a secret's host binding: a bound secret is an integration
// credential, which only uses: actions may attach (03-security).
type SecretResolver interface {
	Resolve(ctx context.Context, name string) (string, error)
	Names(ctx context.Context) ([]string, error)
	Hosts(ctx context.Context, name string) ([]string, error)
}

// IntegrationCredential reports whether a secret belongs to an
// integration: it is bound to hosts, or it is named <integration>.<cred>
// for an installed integration (webhook verification secrets have no
// binding). Such a secret never enters a container or a template; the
// integration's uses: actions attach it through the manifest's auth.
func IntegrationCredential(name string, bound bool, integrations []string) bool {
	if bound {
		return true
	}
	integ, _, ok := strings.Cut(name, ".")
	return ok && contains(integrations, integ)
}

// IntegrationCredentialHint tells an author what to do instead.
func IntegrationCredentialHint(name string) string {
	if integ, _, ok := strings.Cut(name, "."); ok {
		return fmt.Sprintf("call %s through its uses: actions (icaro integration show %s), which attach the credential to its bound hosts", integ, integ)
	}
	return "call the integration through its uses: actions, which attach the credential to its bound hosts; store a container secret without --host"
}

// CronFields are the trigger.* fields of a cron run (scheduler.fire):
// the scheduled and actual fire times (RFC 3339) and whether the fire
// was more than a minute late.
var CronFields = []string{"fired_at", "late", "scheduled_at"}

// Trigger kinds recorded on runs.
const (
	RunTriggerManual      = "manual"
	RunTriggerCron        = "cron"
	RunTriggerIntegration = "integration"
	RunTriggerRedeliver   = "redeliver"
	RunTriggerCall        = "call"
)

// EnqueueRequest asks the engine to start a run. The engine applies the
// workflow's concurrency policy and deduplicates on IdempotencyKey.
type EnqueueRequest struct {
	Workflow    string
	TriggerKind string
	// Trigger is the normalized ${{ trigger.* }} payload.
	Trigger        map[string]any
	IdempotencyKey string // e.g. "<integration>:<delivery id>" or "cron:<workflow>:<fire time>"
	Actor          string
	DeliveryID     string
	// Version runs that version of the workflow instead of the current
	// one (a re-run); RerunOf links the new run to the run it repeats.
	Version int
	RerunOf string
	// ParentRunID and ParentStep make the run a child of a call step
	// (ADR 0038): it joins the parent's tree, the depth and per-root
	// brakes apply, and the step records the child in the same
	// transaction.
	ParentRunID string
	ParentStep  string
}

// EnqueueResult reports what happened to an EnqueueRequest.
type EnqueueResult struct {
	RunID        string `json:"run_id,omitempty"`
	Deduplicated bool   `json:"deduplicated,omitempty"` // an earlier run had the same key
	Skipped      string `json:"skipped,omitempty"`      // reason when no run was created (e.g. concurrency forbid)
	// Version is the workflow version the run executes.
	Version int `json:"version,omitempty"`
}

// Enqueuer is implemented by the workflow service; integrations and the
// scheduler depend only on this.
type Enqueuer interface {
	EnqueueRun(ctx context.Context, req EnqueueRequest) (EnqueueResult, error)
}

// BotStepPost is a bot step's message (ADR 0052).
type BotStepPost struct {
	// Bot is the bot's name.
	Bot string
	// Workflow, RunID and StepID name the step: the message's origin is
	// workflow:<run>/<step>, and a new thread is titled with the workflow
	// and step.
	Workflow, RunID, StepID string
	// Thread is the step's thread key ("" opens a new thread); the bot's
	// thread key is <workflow>/<thread>.
	Thread string
	// Message is the rendered message.
	Message string
	// IdempotencyKey makes a post repeated after a restart find the
	// delivery it made: bot:<run>:<step>:<attempt>.
	IdempotencyKey string
}

// BotSteps posts bot steps' messages and cancels their deliveries: the
// bot inbox. A post books its delivery on the step run in the same
// transaction, and the delivery's end wakes the run.
type BotSteps interface {
	PostStep(ctx context.Context, p BotStepPost) (deliveryID string, err error)
	CancelStep(ctx context.Context, deliveryID, reason string) error
}

// SpecSource lists the active workflows, for trigger routing and cron.
type SpecSource interface {
	ActiveSpecs(ctx context.Context) ([]*Spec, error)
}
