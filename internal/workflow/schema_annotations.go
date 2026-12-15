package workflow

// fieldAnnotations carries the constraints and descriptions reflection
// cannot infer, keyed by <GoType>.<json field>, as JSON fragments merged
// over the reflected property. "notype" drops the inferred JSON type for
// const/enum-only properties.
var fieldAnnotations = map[string]string{
	"Spec.version":            "{\"const\": 1, \"notype\": true}",
	"Spec.name":               "{\"pattern\": \"^[a-z][a-z0-9-]{2,62}$\"}",
	"Spec.description":        "{\"maxLength\": 500}",
	"Spec.concurrency":        "{\"enum\": [\"forbid\", \"queue\", \"replace\", \"allow\"], \"notype\": true}",
	"Spec.env":                "{\"description\": \"Workflow-level environment, available to every step and to interpolation as ${{ env.<key> }}. Values may reference secrets via ${{ secrets.<key> }}; secrets are resolved by the daemon's secret store and never inlined.\"}",
	"Spec.triggers":           "{\"description\": \"Single source of truth for what starts a workflow. Built-in triggers are `manual` and `cron`; everything else is an integration trigger referencing a manifest event (ADR 0007). There is no separate top-level `schedule`; a cron trigger carries its own expression.\"}",
	"Spec.outputs":            "{\"description\": \"Workflow outputs (ADR 0038): a map from name to an expression over the steps' outputs, evaluated when a run succeeds. A call step that calls this workflow exposes them as its outputs. Expressions may use steps, trigger, env, run and workflow, but not secrets.\"}",
	"Spec.checks":             "{\"maxItems\": 10, \"description\": \"Commit checks (ADR 0061): the daemon reports the run's status, and listed steps', to the commit it is about through an integration's checks reporter (GitHub and GitLab commit statuses). Reporting happens outside the step graph, so failures, cancellations and waits show, and it never fails or delays the run.\"}",
	"Spec.steps":              "{\"minItems\": 1}",
	"CheckSpec.integration":   "{\"pattern\": \"^[a-z][a-z0-9-]{1,62}$\", \"description\": \"Integration manifest name; its manifest must declare a checks reporter.\"}",
	"CheckSpec.reporter":      "{\"pattern\": \"^[a-z][a-z0-9-]{1,62}$\", \"description\": \"The manifest's reporter to use; defaults to its default reporter.\"}",
	"CheckSpec.name":          "{\"minLength\": 1, \"maxLength\": 200, \"description\": \"The check's label on the provider, rendered when the run starts over trigger, env, run and workflow. A step's check is named <name> / <step id>.\"}",
	"CheckSpec.target":        "{\"description\": \"What the reporter needs to find the commit (for GitHub repo and sha, for GitLab project_id, sha and ref), as values or templates over trigger, env, run and workflow, rendered when the run starts. A run whose required target renders empty reports nothing.\"}",
	"CheckSpec.steps":         "{\"uniqueItems\": true, \"items\": {\"type\": \"string\", \"pattern\": \"^[a-z][a-z0-9-]{1,62}$\"}, \"description\": \"Steps that get a check of their own.\"}",
	"CheckSpec.summary":       "{\"maxLength\": 20000, \"description\": \"Markdown added to the run's check when it ends, after the table of steps. A template over steps, trigger, env, run and workflow; a step that did not run renders as empty. Not secrets: it is sent to the provider.\"}",
	"CheckSpec.annotations":   "{\"maxLength\": 2000, \"description\": \"A template rendered when the run ends, over the same names as summary, giving a list of file annotations {path, start_line, end_line, level, title, message}, such as ${{ fromJSON(steps.lint.outputs.annotations) }}. Paths are relative to the repository root; level is notice, warning or failure. Entries that do not fit are dropped and counted in the summary; a reporter that takes no annotations (commit statuses) drops them all.\"}",
	"CheckSpec.rerun":         "{\"description\": \"Let the provider's Re-run button rerun the run: the same workflow version and trigger payload, attributed to who pressed it. GitHub check runs only, which need the GitHub App.\"}",
	"TriggerSpec.type":        "{\"enum\": [\"manual\", \"cron\", \"call\"], \"notype\": true, \"description\": \"manual runs start by hand, cron on a schedule, and call from another workflow's call step (ADR 0038); a workflow without a call trigger cannot be called.\"}",
	"TriggerSpec.cron":        "{\"description\": \"Required when type=cron; a standard cron expression.\", \"maxLength\": 100}",
	"TriggerSpec.integration": "{\"pattern\": \"^[a-z][a-z0-9-]{1,62}$\", \"description\": \"Integration manifest name, resolved across installed packs.\"}",
	"TriggerSpec.event":       "{\"description\": \"Event name declared by the manifest's triggers section.\", \"maxLength\": 200}",
	"TriggerSpec.filter":      "{\"description\": \"Optional boolean expression over the normalized ${{ trigger.* }} payload; the run is enqueued only when it holds.\", \"maxLength\": 2000}",
	"RepositoryRef.ref":       "{\"description\": \"Repository identifier/remote.\"}",
	"RepositoryRef.revision":  "{\"description\": \"Branch, tag, or commit. Defaults to the repo's default branch when omitted.\"}",
	"StepSpec.id":             "{\"pattern\": \"^[a-z][a-z0-9-]{1,62}$\"}",
	"StepSpec.image":          "{\"description\": \"Container image reference to run for this step (e.g. ghcr.io/ggrocco/icaro-agent-base:<version> for an agent, or any image for shell/js work). Mutually exclusive with `uses`.\", \"minLength\": 1, \"maxLength\": 512}",
	"StepSpec.uses":           "{\"pattern\": \"^[a-z][a-z0-9-]{1,62}\\\\.[a-z][a-z0-9-]{1,62}$\", \"description\": \"Integration action reference as <integration>.<action> (e.g. slack.post-message), resolved against installed manifest packs. Executed in-process by the daemon's HTTP action executor with host-bound credentials. Mutually exclusive with `image`.\"}",
	"StepSpec.needs":          "{\"uniqueItems\": true}",
	"StepSpec.repository":     "{}",
	"StepSpec.timeout":        "{\"pattern\": \"^[0-9]+(ms|s|m|h)$\"}",
	"StepSpec.retry":          "{\"minimum\": 0, \"maximum\": 5}",
	"StepSpec.command":        "{\"description\": \"Command run inside the image (image steps only; semantic validation rejects it on uses steps). For an agent image this is the agent CLI invocation.\", \"maxLength\": 20000}",
	"StepSpec.env":            "{\"description\": \"Step-level environment, merged over workflow env. Supports interpolation. Image steps only.\"}",
	"StepSpec.input":          "{\"description\": \"Inputs to the step. For uses steps these are validated against the action's typed input declaration in the manifest. Values may use ${{ steps.<id>.outputs.<key> }}, ${{ trigger.<key> }}, ${{ env.<key> }}, and ${{ secrets.<key> }} interpolation.\"}",
	"StepSpec.outputs":        "{\"description\": \"Named outputs this step produces, consumable by dependent steps. For image steps, values describe how each is captured (e.g. from stdout, a file, or a JSON path). For uses steps, outputs are declared by the action's manifest and this field is not set (semantic validation rejects it).\"}",
	"StepSpec.when":           "{\"description\": \"Optional gating on any step: a boolean expression over interpolated values that must hold for the step to run. This replaces a dedicated condition step type. The expression grammar is defined separately and validated semantically.\", \"maxLength\": 2000}",
	"StepSpec.approval":       "{\"description\": \"Waits for a person to approve or reject the run (ADR 0030). Approving succeeds the step with outputs approved_by and comment; rejecting fails it, so steps that need it are skipped. The step's timeout, when set, is the decision deadline; without one the step waits until someone decides or cancels the run.\"}",
	"StepSpec.wait":           "{\"pattern\": \"^[0-9]+(s|m|h)$\", \"description\": \"Pauses the run for this long (e.g. 10m, 24h; at most 720h) before steps that need this one start (ADR 0030).\"}",
	"StepSpec.agent":          "{\"description\": \"Runs an agent profile's CLI (Claude Code or Codex) headless as the step, under the operator's login, egress allowlist and credential injection (ADR 0037). Its final answer is the built-in output `result`; declared outputs are captured from /icaro/output.json as on image steps.\"}",
	"StepSpec.call":           "{\"description\": \"Runs another workflow as a child run and waits for it (ADR 0038). The run is parked meanwhile and holds no slot. The step succeeds with the child's workflow outputs as its outputs, and fails when the child fails or is cancelled. The step's timeout, when set, is a deadline for the child, which is cancelled past it.\"}",
	"CallSpec.workflow":       "{\"pattern\": \"^[a-z][a-z0-9-]{2,62}$\", \"description\": \"The literal name of the workflow to call; it must have a call trigger. Never an expression, so the call graph is known before a run.\"}",
	"CallSpec.input":          "{\"description\": \"The child run's trigger.* payload. It must supply exactly the trigger fields the child reads. Values may use steps, trigger, env, run and workflow interpolation, but not secrets: the payload is stored with the child run.\"}",
	"AgentSpec.profile":       "{\"pattern\": \"^[a-z][a-z0-9_-]{0,62}$\", \"description\": \"The agent profile to run under; it must be listed in the operator's workflows.agent_profiles. Defaults to the first listed profile.\"}",
	"AgentSpec.prompt":        "{\"minLength\": 1, \"maxLength\": 100000, \"description\": \"What the agent is asked to do, fed on stdin. Supports interpolation over steps, trigger, env, run and workflow; secrets are not allowed, since the prompt is stored, displayed and sent to the provider. Pass secrets the agent needs through env.\"}",
	"AgentSpec.params":        "{\"description\": \"The harness's declared params (for example model and max_turns), validated against the agent catalog.\"}",
	"AgentSpec.memory":        "{\"description\": \"Whether the step gets the memory MCP server, scoped server-side (default true).\"}",
	"StepSpec.await":          "{\"description\": \"Waits for a verified integration event that matches the step's key (ADR 0032). The step's timeout is required (at most 720h) and is the deadline; past it the step fails. Outputs are the event's payload fields plus delivery_id.\"}",
	"AwaitSpec.integration":   "{\"pattern\": \"^[a-z][a-z0-9-]{1,62}$\", \"description\": \"Integration manifest name, resolved across installed packs.\"}",
	"AwaitSpec.event":         "{\"description\": \"Event name declared by the manifest's triggers section.\", \"maxLength\": 200}",
	"AwaitSpec.key":           "{\"description\": \"Template rendered once when the step starts, over steps (of needs ancestors), trigger, env, run and workflow; not secrets, since the key is stored and shown.\", \"minLength\": 1, \"maxLength\": 2000}",
	"AwaitSpec.match":         "{\"description\": \"Expression over the incoming event's normalized payload (event.*); the event correlates when its value, as a string, equals the rendered key.\", \"minLength\": 1, \"maxLength\": 2000}",
	"AwaitSpec.filter":        "{\"description\": \"Optional boolean expression over event.*, evaluated after match; a correlated event that fails it is ignored and the step keeps waiting.\", \"maxLength\": 2000}",
	"StepSpec.bot":            "{\"description\": \"Posts a message to a bot and waits for its reply (ADR 0052). The run is parked meanwhile and holds no slot. The step succeeds with outputs reply, status and delivery when the delivery completes, and fails when it ends otherwise; retry posts a new message. The step's timeout, when set, is a deadline past which the delivery is cancelled. A paused or archived bot fails the step at start.\"}",
	"BotSpec.name":            "{\"pattern\": \"^[a-z][a-z0-9-]{0,62}$\", \"description\": \"The literal name of the bot to message.\"}",
	"BotSpec.thread":          "{\"pattern\": \"^[a-z0-9][a-z0-9._-]{0,62}$\", \"description\": \"Optional thread key. The step continues the bot's open thread with the key <workflow>/<thread>, or opens it, so a recurring job keeps one conversation across runs. Without it each attempt opens a new task thread titled with the workflow and step.\"}",
	"BotSpec.message":         "{\"minLength\": 1, \"maxLength\": 32768, \"description\": \"What the bot is asked. Supports interpolation over steps, trigger, env, run and workflow; secrets are not allowed, since the message is stored in the bot's thread, shown and sent to the provider. The bot sees it as untrusted text.\"}",
	"ApprovalSpec.message":    "{\"description\": \"What the approver is asked, shown in the UI and the CLI. Supports interpolation over steps, trigger, env, run and workflow; secrets are not allowed, since the text is displayed.\", \"maxLength\": 2000}",
}

// Document-level and $defs-level schema text.
const (
	schemaTitle                   = "Icaro Workflow v1"
	schemaDescription             = "A workflow orchestrates sessions (ADR 0002). It is not general-purpose CI. Data flow between steps is part of the contract: steps expose `outputs`, later steps reference them via ${{ steps.<id>.outputs.<key> }} interpolation. Runs started by an integration trigger also expose the normalized event payload as ${{ trigger.<key> }} (ADR 0007)."
	integrationTriggerDescription = "Subscribes the workflow to an event defined by an integration manifest (e.g. integration: github, event: pull_request.opened). The manifest verifies the inbound webhook and normalizes its payload into the ${{ trigger.* }} context. Manual runs prompt for the payload fields."
	repositoryRefDescription      = "A repository resolved once per (ref, revision) for the run."
	stepDescription               = "A step takes exactly one of eight forms. `image` runs a container image — the general compute primitive (a shell command, a JS runtime, any tool); `agent` runs an agent profile's CLI headless under the operator's login and network policy (ADR 0037); `uses` invokes a declarative integration action (e.g. slack.post-message) executed in-process by the daemon — no container (ADR 0007); `call` runs another workflow as a child run and returns its workflow outputs (ADR 0038); `bot` posts a message to a bot and returns its reply (ADR 0052). `approval` waits for a person to approve or reject the run, `wait` pauses it for a duration, and `await` waits for a matching integration event; none of them runs anything, and the run is parked while they wait (ADRs 0030, 0032), as it is while a call step waits for its child or a bot step for its reply. All forms are full DAG citizens of needs and when; retry applies to image, agent, uses, call and bot steps, env and outputs to image and agent steps, input to uses steps, and command to image steps only. Conditional execution is expressed with `when` rather than a dedicated step type."
	approvalDescription           = "A human approval gate (ADR 0030)."
	callDescription               = "A call step (ADR 0038): another workflow runs as a child of this run, with its own steps, workspace, concurrency and history."
	agentDescription              = "An agent step (ADR 0037): the profile's agent CLI runs one unattended, one-shot task in /workspace."
	awaitDescription              = "Waits for a verified integration event correlated to the run by a rendered key (ADR 0032)."
	checkDescription              = "A commit check (ADR 0061): the run's state, a table of its steps and a link to it, published to the commit through an integration's checks reporter."
	botDescription                = "A bot step (ADR 0052): a message posted to a persistent bot's inbox, with origin workflow:<run>/<step>, and the bot's reply."
)
