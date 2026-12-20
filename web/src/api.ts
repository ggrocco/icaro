// Thin client for the daemon's HTTP API. The UI authenticates with an
// HttpOnly cookie session created by pasting a token; every mutation also
// sends the CSRF header the daemon requires for cookie-authenticated calls.

export interface Issue {
  path: string;
  message: string;
  hint?: string;
}

export class ApiError extends Error {
  status: number;
  issues: Issue[];
  constructor(status: number, message: string, issues: Issue[] = []) {
    super(message);
    this.status = status;
    this.issues = issues;
  }
}

export const CSRF_HEADER = "X-Icaro-CSRF";

export async function request<T>(method: string, path: string, body?: unknown, raw = false): Promise<T> {
  const headers: Record<string, string> = {};
  let payload: BodyInit | undefined;
  if (body !== undefined) {
    if (typeof body === "string") {
      headers["Content-Type"] = "application/yaml";
      payload = body;
    } else {
      headers["Content-Type"] = "application/json";
      payload = JSON.stringify(body);
    }
  }
  if (method !== "GET") headers[CSRF_HEADER] = "1";
  const res = await fetch(path, { method, headers, body: payload, credentials: "same-origin" });
  if (!res.ok) {
    let msg = res.statusText;
    let issues: Issue[] = [];
    try {
      const j = await res.json();
      msg = j.error || msg;
      issues = j.issues || [];
    } catch {
      /* not JSON */
    }
    throw new ApiError(res.status, msg, issues);
  }
  if (raw) return (await res.text()) as unknown as T;
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export interface TriggerSpec {
  type?: string;
  cron?: string;
  integration?: string;
  event?: string;
  filter?: string;
}

export interface WorkflowInfo {
  name: string;
  description?: string;
  version: number;
  status: string;
  concurrency?: string;
  steps: string[];
  triggers?: TriggerSpec[];
  trigger_fields?: { required: string[]; optional: string[] };
  // Call steps (ADR 0038): a callable workflow has a call trigger; outputs
  // are its workflow outputs, callers the workflows that call it (single
  // workflow only).
  callable?: boolean;
  outputs?: string[];
  callers?: string[];
  created_at: string;
  updated_at: string;
  yaml?: string;
  spec?: unknown;
}

export interface VersionInfo {
  version: number;
  actor: string;
  created_at: string;
  yaml?: string;
}

export interface StepInfo {
  id: string;
  kind?: string;
  needs?: string[];
  status: string;
  attempt: number;
  exit_code?: number;
  outputs: Record<string, unknown>;
  error?: string;
  log_size: number;
  started_at?: string;
  finished_at?: string;
  approval?: ApprovalInfo;
  agent?: AgentStepInfo;
  call?: CallStepInfo;
  await?: AwaitInfo;
  bot?: BotStepInfo;
  // ADR 0062: a step of the finally graph, and the step's recoveries.
  finally?: boolean;
  recoveries?: Recovery[];
}

// One recovery of a step (ADR 0062): the failed attempt an agent read,
// what it decided and why, and why the recovery itself failed, if it
// did. Its log is kept under log_attempt.
export interface Recovery {
  attempt: number;
  decision: "retry" | "fail";
  note?: string;
  error?: string;
  at: string;
  log_attempt?: number;
}

// A bot step (ADR 0052): the bot it messages, its thread key, and the
// delivery of its latest attempt with that delivery's status and thread.
// Its reply is outputs.reply.
export interface BotStepInfo {
  bot: string;
  thread?: string;
  delivery_id?: string;
  status?: string;
  thread_id?: string;
}

// A call step (ADR 0038): the workflow it calls and the child run of its
// latest attempt. Its outputs are the child's workflow outputs.
export interface CallStepInfo {
  workflow: string;
  run_id?: string;
  status?: string;
  version?: number;
}

// An agent step (ADR 0037): what ran it, what it was asked and what it
// used. Its final answer is outputs.result.
export interface AgentStepInfo {
  profile: string;
  cli?: string;
  image_digest?: string;
  params?: Record<string, unknown>;
  memory: boolean;
  prompt?: string;
  usage: { input: number; output: number; cache_read?: number; cache_write?: number; cost_usd_estimate?: number };
}

// A profile agent steps may use, with its harness's declared params.
export interface AgentProfileInfo {
  name: string;
  agent: string;
  default?: boolean;
  params: { name: string; type: "string" | "int" | "bool" | "enum"; enum?: string[]; min?: number; flag: string; description?: string }[];
}

// An await step that started (ADR 0032): the event it waits for, the key
// rendered when it started, its deadline, and how it ended. delivery_id
// is "manual:<id>" when a person resolved it.
export interface AwaitInfo {
  integration: string;
  event: string;
  key: string;
  state: "waiting" | "matched" | "expired" | "cancelled";
  deadline: string;
  delivery_id?: string;
  actor?: string;
  decided_at?: string;
}

// The request and decision of an approval step. decision is empty while it
// waits; deadline is when an undecided approval expires.
export interface ApprovalInfo {
  message: string;
  decision?: "approved" | "rejected" | "expired";
  actor?: string;
  comment?: string;
  decided_at?: string;
  deadline?: string;
}

export interface RunInfo {
  id: string;
  workflow: string;
  version: number;
  status: string;
  trigger_kind: string;
  trigger?: Record<string, unknown>;
  // The rendered concurrency key (ADR 0062); absent covers the workflow.
  concurrency_key?: string;
  rerun_of?: string;
  // Lineage (ADR 0038): a child of a call step names its parent; depth is
  // 0 for a root. outputs are the workflow outputs of a succeeded run.
  root_run_id?: string;
  parent_run_id?: string;
  depth?: number;
  outputs?: Record<string, unknown>;
  error?: string;
  created_at: string;
  started_at?: string;
  finished_at?: string;
  steps?: StepInfo[];
  checks?: RunCheck[];
}

// RunCheck is one commit check a run reports through an integration's
// checks reporter (ADR 0061). off says why it is not reported at all;
// note what the reporter chose (such as commit statuses for lack of the
// GitHub App); url is the check's page on the provider; error and
// attempts describe failing reports, which keep being retried.
export interface RunCheck {
  integration: string;
  reporter: string;
  name: string;
  step?: string;
  state: string;
  off?: string;
  note?: string;
  url?: string;
  error?: string;
  failing_since?: string;
  attempts?: number;
  updated_at: string;
}

export interface ValidateResult {
  valid: boolean;
  name?: string;
  issues: Issue[];
}

export interface InputInfo {
  type: string;
  required?: boolean;
  description?: string;
  default?: unknown;
}

export interface ActionInfo {
  ref: string;
  description?: string;
  inputs: Record<string, InputInfo>;
  outputs: string[];
  hosts: string[];
  writes?: boolean;
}

// ReporterInfo is an integration's checks reporter (ADR 0061): the target
// fields a workflow's checks block gives it, and what it can do.
export interface ReporterInfo {
  integration: string;
  name: string;
  description?: string;
  default?: boolean;
  target: Record<string, InputInfo>;
  fallback?: string;
  annotations?: number;
  rerun?: boolean;
}

export interface EventInfo {
  integration: string;
  event: string;
  description?: string;
  fields: string[];
}

// IntegrationInfo is a loaded integration; the detail call adds the typed
// events/actions and the manifest source.
export interface IntegrationInfo {
  name: string;
  pack: string;
  file?: string;
  description?: string;
  hosts: string[];
  auth?: string[];
  verify?: string;
  events: string[];
  actions: string[];
  shadows_builtin?: boolean;
  event_details?: Record<string, EventInfo>;
  action_details?: Record<string, ActionInfo>;
  reporter_details?: Record<string, ReporterInfo>;
  manifest?: string;
}

// GitHubAppInfo is a configured GitHub App's public facts (ADR 0041).
export interface GitHubAppInfo {
  app_id: string;
  slug?: string;
  owner?: string;
  html_url?: string;
  install_url?: string;
}

// GitHubAppFlow is a GitHub App Manifest flow: start_url is the daemon page
// that posts the manifest to GitHub; it ends done (app set) or failed.
export interface GitHubAppFlow {
  id: string;
  integration: string;
  start_url: string;
  expires_at: string;
  status: string;
  error?: string;
  webhook_active: boolean;
  app?: GitHubAppInfo;
}

export interface GitHubInstallation {
  id: number;
  account: string;
  target_type?: string;
  repository_selection?: string;
  suspended: boolean;
  removed: boolean;
}

// GitHubAppStatus is the auth an integration's actions use (app, token or
// none), its App and the installations the daemon recorded.
export interface GitHubAppStatus {
  integration: string;
  mode: string;
  host: string;
  app_id?: string;
  app?: GitHubAppInfo;
  installations: GitHubInstallation[] | null;
  last_token_error?: { error: string; at: string };
  web_base: string;
}

export interface Delivery {
  id: string;
  integration: string;
  workflow?: string;
  status: string;
  error?: string;
  verified: boolean;
  verify_error?: string;
  received_at: string;
  redelivery_of?: string;
  events: { event: string; payload?: Record<string, unknown>; error?: string; resumed?: { workflow: string; run_id: string; step: string }[] }[];
  results: { workflow: string; event: string; run_id?: string; skipped?: string; deduplicated?: boolean; filtered?: boolean; error?: string; rerun_of?: string }[];
  headers?: Record<string, string[]>;
  body?: string;
}

// UsageRecord is one (provider, source, day, model) row of `icaro usage`;
// rows with an error are sources that could not be read (ADR 0022).
export interface UsageRecord {
  provider: string;
  source: string;
  day: string;
  model: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  messages: number;
  cost_usd_estimate?: number;
  confidence: string;
  error?: string;
}

export interface UsageReport {
  timezone: string;
  since: string;
  daily_limit_usd?: number;
  records: UsageRecord[];
  alerts: { day: string; spent_usd_estimate: number; limit_usd: number; partial?: boolean }[];
}

// HostInfo is this machine ("local", no sign-in) or a remote Ícaro daemon
// the local daemon is signed in to (ADR 0034).
export interface HostInfo {
  alias: string;
  label: string;
  url?: string;
  local?: boolean;
  principal?: string;
  scope?: string;
  signed_in_at?: string;
}

// HostWorkflow is a workflow with the host it lives on; ref is alias:name.
export interface HostWorkflow extends WorkflowInfo {
  host: string;
  host_label: string;
  ref: string;
  ui_url?: string;
}

export interface HostListing {
  workflows: HostWorkflow[];
  hosts: (HostInfo & { workflows: number; error?: string })[];
}

// Me is who the UI acts as; local is the trusted loopback UI, which has
// no session to sign in to or out of.
export interface Me {
  name: string;
  scope: string;
  local?: boolean;
}

// Vault (ADR 0049): entries are listed without their values, which only
// agents of granted sessions can read; every access is audited.
export interface VaultGrant {
  profile: string;
  project?: string;
  created_at: string;
  created_by?: string;
}

export interface VaultEntry {
  name: string;
  kind: string;
  url?: string;
  fields: string[];
  grants?: VaultGrant[];
  created_at: string;
  updated_at: string;
  created_by?: string;
}

export interface VaultAuditRow {
  id: string;
  at: string;
  action: string;
  entry?: string;
  field?: string;
  principal?: string;
  session_id?: string;
  profile?: string;
  project?: string;
  outcome: string;
  reason?: string;
}

export interface VaultAuditQuery {
  entry?: string;
  session?: string;
  action?: string;
  limit?: number;
}

export const query = (q: Record<string, string | number | undefined>) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(q)) if (v !== undefined && v !== "") p.set(k, String(v));
  const s = p.toString();
  return s ? "?" + s : "";
};

// screenURL is the WebSocket at path on this daemon, opened as viewer
// connection viewer: the id that may take the screen's control lease.
const screenURL = (path: string, viewer: string | undefined, loc: Pick<Location, "protocol" | "host">) =>
  `${loc.protocol === "https:" ? "wss:" : "ws:"}//${loc.host}${path}` + (viewer ? "?viewer=" + encodeURIComponent(viewer) : "");

// desktopURL is the WebSocket of a session's desktop (ADR 0050): its
// computer's screen.
export const desktopURL = (id: string, viewer?: string, loc: Pick<Location, "protocol" | "host"> = window.location) =>
  screenURL(`/api/v1/sessions/${encodeURIComponent(id)}/desktop`, viewer, loc);

// botDesktopURL is the WebSocket of a bot's computer screen (ADR 0056);
// opening it starts the computer.
export const botDesktopURL = (name: string, viewer?: string, loc: Pick<Location, "protocol" | "host"> = window.location) =>
  screenURL(`/api/v1/bots/${encodeURIComponent(name)}/computer/desktop`, viewer, loc);

// newViewerID draws a viewer connection's id: 24 random URL-safe
// characters, new for each connection (ADR 0056).
export const newViewerID = () => {
  const b = new Uint8Array(18);
  crypto.getRandomValues(b);
  return btoa(String.fromCharCode(...b)).replace(/\+/g, "-").replace(/\//g, "_");
};

// Takeover is a desktop's control lease, or a bot's request for one.
export interface Takeover {
  id?: string;
  requested_by?: string;
  delivery?: string;
  tab?: string;
  message?: string;
  actor?: string;
  status: "requested" | "active" | "ended";
  outcome?: "returned" | "cancelled" | "expired";
  created_at: string;
  started_at?: string;
  ended_at?: string;
}

export const api = {
  vault: () => request<{ entries: VaultEntry[] }>("GET", "/api/v1/vault").then((r) => r.entries ?? []),
  vaultAudit: (q: VaultAuditQuery = {}) =>
    request<{ audit: VaultAuditRow[] }>("GET", "/api/v1/vault/audit" + query({ ...q })).then((r) => r.audit ?? []),

  // A session desktop's control lease, held by one viewer connection.
  takeDesktop: (id: string, viewer: string) =>
    request<Takeover>("POST", `/api/v1/sessions/${encodeURIComponent(id)}/desktop/control`, { viewer }),
  releaseDesktop: (id: string) => request<Takeover>("DELETE", `/api/v1/sessions/${encodeURIComponent(id)}/desktop/control`),

  me: () => request<Me>("GET", "/api/v1/ui/me"),
  login: (token: string) => request<Me>("POST", "/api/v1/ui/login", { token }),
  logout: () => request<void>("POST", "/api/v1/ui/logout"),

  hosts: () => request<{ hosts: HostInfo[] }>("GET", "/api/v1/hosts").then((r) => r.hosts ?? []),
  hostLogin: (h: { alias: string; label: string; url: string; token: string }) => request<HostInfo>("POST", "/api/v1/hosts", h),
  hostLogout: (alias: string) => request<void>("DELETE", `/api/v1/hosts/${encodeURIComponent(alias)}`),
  // Every host's workflows, fetched by the daemon from all hosts at once.
  hostWorkflows: () => request<HostListing>("GET", "/api/v1/hosts/workflows"),

  schema: () => request<object>("GET", "/api/v1/schema/workflow"),
  workflows: () => request<{ workflows: WorkflowInfo[] }>("GET", "/api/v1/workflows").then((r) => r.workflows ?? []),
  workflow: (name: string) => request<WorkflowInfo>("GET", `/api/v1/workflows/${encodeURIComponent(name)}`),
  validate: (yaml: string) => request<ValidateResult>("POST", "/api/v1/workflows/validate", yaml),
  apply: (yaml: string) => request<WorkflowInfo>("POST", "/api/v1/workflows", yaml),
  versions: (name: string) =>
    request<{ versions: VersionInfo[] }>("GET", `/api/v1/workflows/${encodeURIComponent(name)}/versions`).then((r) => r.versions ?? []),
  version: (name: string, v: number) => request<VersionInfo>("GET", `/api/v1/workflows/${encodeURIComponent(name)}/versions/${v}`),
  setEnabled: (name: string, enabled: boolean) =>
    request<WorkflowInfo>("POST", `/api/v1/workflows/${encodeURIComponent(name)}/${enabled ? "enable" : "disable"}`),

  run: (name: string, trigger: Record<string, unknown>) =>
    request<RunInfo>("POST", `/api/v1/workflows/${encodeURIComponent(name)}/runs`, { trigger }),
  runs: (workflow?: string) =>
    request<{ runs: RunInfo[] }>("GET", `/api/v1/runs${workflow ? `?workflow=${encodeURIComponent(workflow)}` : ""}`).then((r) => r.runs ?? []),
  getRun: (id: string) => request<RunInfo>("GET", `/api/v1/runs/${id}`),
  cancel: (id: string) => request<RunInfo>("POST", `/api/v1/runs/${id}/cancel`),
  // A re-run starts the same workflow with the same trigger payload.
  // The same workflow version and trigger the run had (POST .../rerun).
  rerun: (run: RunInfo) => request<RunInfo>("POST", `/api/v1/runs/${encodeURIComponent(run.id)}/rerun`),
  // Approve or reject a waiting approval step; the caller is the approver.
  decide: (id: string, step: string, approve: boolean, comment: string) =>
    request<RunInfo>("POST", `/api/v1/runs/${encodeURIComponent(id)}/steps/${encodeURIComponent(step)}/${approve ? "approve" : "reject"}`, { comment }),
  // Resolve a waiting await step by hand with an event payload.
  deliver: (id: string, step: string, payload: Record<string, unknown>) =>
    request<RunInfo>("POST", `/api/v1/runs/${encodeURIComponent(id)}/steps/${encodeURIComponent(step)}/deliver`, { payload }),
  stepLogs: (id: string, step: string, attempt?: number) =>
    request<string>("GET", `/api/v1/runs/${id}/steps/${encodeURIComponent(step)}/logs${attempt ? `?attempt=${attempt}` : ""}`, undefined, true),

  integrations: () => request<{ integrations: IntegrationInfo[] }>("GET", "/api/v1/integrations").then((r) => r.integrations ?? []),
  agentProfiles: () => request<{ profiles: AgentProfileInfo[] }>("GET", "/api/v1/agent-profiles").then((r) => r.profiles ?? []),
  integration: (name: string) => request<IntegrationInfo>("GET", `/api/v1/integrations/${encodeURIComponent(name)}`),
  // integrationDetails loads typed actions/events for every integration
  // (forms for uses: steps, event pickers for triggers).
  integrationDetails: async () => Promise.all((await api.integrations()).map((i) => api.integration(i.name))),
  saveManifest: (name: string, yaml: string) =>
    request<{ pack: string; commit: string; changed: boolean }>("PUT", `/api/v1/integrations/${encodeURIComponent(name)}/manifest`, yaml),
  githubAppStatus: (name: string) => request<GitHubAppStatus>("GET", `/api/v1/integrations/${encodeURIComponent(name)}/github-app`),
  beginGitHubApp: (name: string, org: string, appName: string) =>
    request<GitHubAppFlow>("POST", `/api/v1/integrations/${encodeURIComponent(name)}/github-app`, { org, name: appName }),
  githubAppFlow: (id: string) => request<GitHubAppFlow>("GET", `/api/v1/github-app/flows/${encodeURIComponent(id)}`),
  useGitHubApp: (name: string, appID: string, privateKey: string) =>
    request<GitHubAppInfo>("PUT", `/api/v1/integrations/${encodeURIComponent(name)}/github-app`, { app_id: appID, private_key: privateKey }),
  pushPack: (pack: string) => request<{ pushed: boolean }>("POST", `/api/v1/packs/${encodeURIComponent(pack)}/push`),

  deliveries: () => request<{ deliveries: Delivery[] }>("GET", "/api/v1/deliveries").then((r) => r.deliveries ?? []),
  delivery: (id: string) => request<Delivery>("GET", `/api/v1/deliveries/${id}`),
  redeliver: (id: string) => request<Delivery>("POST", `/api/v1/deliveries/${id}/redeliver`),

  usage: (since: string) => request<UsageReport>("GET", `/api/v1/usage?since=${encodeURIComponent(since)}`),
};

export type RunEvent =
  | { type: "status"; run: RunInfo; final: boolean }
  | { type: "step"; step: string; attempt: number; status: string }
  | { type: "log"; step: string; attempt: number; offset: number; line: string };

// subscribeRun follows a run over SSE (one stream per run): a snapshot
// with the log backlog, then step/log events, then "end". The stream is
// closed on "end" so the browser does not reconnect to a finished run. A
// resync (the client fell behind) reopens the stream; the backlog it
// sends again is dropped by offset (see appendLog).
export function subscribeRun(id: string, onEvent: (e: RunEvent) => void, onError?: () => void): () => void {
  let es: EventSource | undefined;
  let closed = false;
  const data = (m: Event) => JSON.parse((m as MessageEvent).data);
  const open = () => {
    const s = new EventSource(`/api/v1/runs/${id}/events?logs=1`, { withCredentials: true });
    es = s;
    s.addEventListener("snapshot", (m) => onEvent({ type: "status", run: data(m), final: false }));
    s.addEventListener("end", (m) => {
      closed = true;
      onEvent({ type: "status", run: data(m), final: true });
      s.close();
    });
    s.addEventListener("step", (m) => {
      const d = data(m);
      onEvent({ type: "step", step: d.step, attempt: d.attempt, status: d.status });
    });
    s.addEventListener("log", (m) => {
      const d = data(m);
      onEvent({ type: "log", step: d.step, attempt: d.attempt, offset: d.offset, line: d.line ?? "" });
    });
    s.addEventListener("resync", () => {
      s.close();
      onError?.();
      if (!closed) setTimeout(() => !closed && open(), 250);
    });
    if (onError) s.onerror = onError;
  };
  open();
  return () => {
    closed = true;
    es?.close();
  };
}

// StepLog is one step's log as the run view shows it: the lines of its
// latest attempt and the file offset after the last of them.
export interface StepLog {
  attempt: number;
  offset: number;
  text: string;
}

// appendLog adds a log event to the run view's logs. A line at or before
// the offset already shown is dropped: a reconnecting stream sends the
// backlog again. A newer attempt replaces the step's log, an older one is
// ignored. When nothing changes the same object comes back, so React does
// not re-render.
export function appendLog(
  logs: Record<string, StepLog>,
  e: { step: string; attempt: number; offset: number; line: string },
): Record<string, StepLog> {
  const cur = logs[e.step];
  if (cur && (e.attempt < cur.attempt || (e.attempt === cur.attempt && e.offset <= cur.offset))) return logs;
  const text = cur && cur.attempt === e.attempt ? cur.text : "";
  return { ...logs, [e.step]: { attempt: e.attempt, offset: e.offset, text: text + e.line + "\n" } };
}

export const terminal = (status: string) => ["succeeded", "failed", "cancelled"].includes(status);
