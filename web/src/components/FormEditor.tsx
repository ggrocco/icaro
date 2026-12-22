import { cloneElement, useEffect, useId, useMemo, useRef, useState } from "react";
import type { ActionInfo, AgentProfileInfo, EventInfo, IntegrationInfo, WorkflowInfo } from "../api";
import { defaultReporter, suggestTarget } from "../checks";
import { stepSummary } from "../graph";
import { loadCollapsed, saveCollapsed } from "../prefs";
import { getIn, parse, setIn, stepCount } from "../yamldoc";
import { Icon } from "./icons";

interface Props {
  yaml: string;
  onChange: (yaml: string) => void;
  integrations: IntegrationInfo[];
  // agentProfiles are the operator's workflows.agent_profiles (ADR 0037).
  agentProfiles?: AgentProfileInfo[];
  // workflows are the stored workflows; call steps offer the callable
  // ones, with their trigger fields as inputs (ADR 0038).
  workflows?: WorkflowInfo[];
  // issues are the daemon's validation issues; a collapsed step shows how
  // many point into it.
  issues?: { path: string }[];
  // focus opens a step and scrolls to it (a click on the graph); seq makes
  // a second click on the same step count.
  focus?: { id: string; seq: number };
  // remember names the stored workflow being edited; its collapsed steps
  // are kept in this browser between visits. A new workflow has none.
  remember?: string;
}

// stepIssues counts the issues whose JSON Pointer is inside step i.
export function stepIssues(issues: { path: string }[], i: number): number {
  return issues.filter((x) => x.path === `/steps/${i}` || x.path.startsWith(`/steps/${i}/`)).length;
}

type KV = Record<string, string>;

// FormEditor edits a workflow through the YAML Document, so unknown
// fields and comments survive every edit (Phase 4: "a round-trip does not
// lose unknown fields").
export function FormEditor({ yaml, onChange, integrations, agentProfiles = [], workflows = [], issues = [], focus, remember }: Props) {
  const doc = useMemo(() => parse(yaml), [yaml]);
  // Collapsed steps, by id: a long workflow folds down to one line a step.
  // A step's id only changes while it is open, so the key holds.
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(() => (remember ? loadCollapsed(remember) : new Set()));
  // Only a person's own folding is saved, never the state a load set.
  const touched = useRef(false);
  useEffect(() => {
    touched.current = false;
    setCollapsed(remember ? loadCollapsed(remember) : new Set());
  }, [remember]);
  useEffect(() => {
    if (!remember || !touched.current || doc.errors.length) return;
    // Keep only ids the workflow still has, so removed steps drop out.
    const present = new Set(Array.from({ length: stepCount(doc) }, (_, i) => String(getIn(doc, ["steps", i, "id"]) ?? "")));
    saveCollapsed(remember, [...collapsed].filter((id) => present.has(id)));
    // doc is read as of this change; a later edit alone saves nothing.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [collapsed, remember]);
  const uid = useId();
  useEffect(() => {
    if (!focus) return;
    touched.current = true;
    setCollapsed((c) => {
      const next = new Set(c);
      next.delete(focus.id);
      return next;
    });
    const i = String(focus.id);
    requestAnimationFrame(() => document.getElementById(`${uid}-step-${i}`)?.scrollIntoView({ behavior: "smooth", block: "start" }));
  }, [focus, uid]);
  const actions = useMemo(() => {
    const m = new Map<string, ActionInfo>();
    for (const i of integrations) for (const a of Object.values(i.action_details ?? {})) m.set(a.ref, a);
    return m;
  }, [integrations]);

  if (doc.errors.length) {
    return (
      <div className="notice error" role="alert">
        The YAML does not parse ({doc.errors[0].message}). Fix it in the YAML tab; the form edits a valid document.
      </div>
    );
  }

  const update = (path: (string | number)[], value: unknown) => {
    const d = parse(yaml);
    setIn(d, path, value);
    onChange(d.toString());
  };
  const mutate = (fn: (d: ReturnType<typeof parse>) => void) => {
    const d = parse(yaml);
    fn(d);
    onChange(d.toString());
  };

  const n = stepCount(doc);
  const ids = Array.from({ length: n }, (_, i) => String(getIn(doc, ["steps", i, "id"]) ?? ""));
  const triggers = (getIn<unknown[]>(doc, ["triggers"]) ?? []) as Record<string, string>[];
  const keyOf = (i: number) => ids[i] || `#${i}`;
  const fold = (next: ReadonlySet<string>) => {
    touched.current = true;
    setCollapsed(next);
  };
  const toggle = (k: string) => {
    touched.current = true;
    setCollapsed((c) => {
      const next = new Set(c);
      if (!next.delete(k)) next.add(k);
      return next;
    });
  };
  const allCollapsed = n > 0 && ids.every((_, i) => collapsed.has(keyOf(i)));

  return (
    <form className="form" onSubmit={(e) => e.preventDefault()}>
      <fieldset>
        <legend>Workflow</legend>
        <Field label="Name" hint="lowercase letters, digits and dashes">
          <input value={String(getIn(doc, ["name"]) ?? "")} onChange={(e) => update(["name"], e.target.value)} />
        </Field>
        <Field label="Description">
          <input value={String(getIn(doc, ["description"]) ?? "")} onChange={(e) => update(["description"], e.target.value)} />
        </Field>
        <Field label="Concurrency">
          <select value={String(getIn(doc, ["concurrency"]) ?? "")} onChange={(e) => update(["concurrency"], e.target.value)}>
            <option value="">default (allow)</option>
            {["forbid", "queue", "replace", "allow"].map((c) => (
              <option key={c}>{c}</option>
            ))}
          </select>
        </Field>
        <Field label="Concurrency key" hint="the policy applies per key, e.g. ${{ trigger.repo }}#${{ trigger.issue_number }}; reads trigger, env and workflow">
          <input value={String(getIn(doc, ["concurrency_key"]) ?? "")} onChange={(e) => update(["concurrency_key"], e.target.value || undefined)} />
        </Field>
        <Field label="Runs per key" hint="at most this many runs of one key in 24 hours; empty is no cap">
          <input
            type="number"
            min={1}
            max={1000}
            value={String(getIn(doc, ["limits", "runs_per_key"]) ?? "")}
            onChange={(e) => update(["limits", "runs_per_key"], e.target.value === "" ? undefined : Number(e.target.value))}
          />
        </Field>
        <KVEditor label="Environment" value={(getIn<KV>(doc, ["env"]) ?? {}) as KV} onChange={(v) => update(["env"], Object.keys(v).length ? v : undefined)} />
        {stepCount(doc, "finally") > 0 && (
          <p className="muted small">
            {stepCount(doc, "finally")} finally step(s) run after the main steps; edit them in YAML.
          </p>
        )}
      </fieldset>

      <fieldset>
        <legend>Triggers</legend>
        {triggers.length === 0 && <p className="muted">No triggers: the workflow runs manually.</p>}
        {triggers.map((t, i) => (
          <div className="row" key={i}>
            <select
              aria-label={`Trigger ${i + 1} kind`}
              value={t.integration ? `int:${t.integration}` : t.type ?? "manual"}
              onChange={(e) => {
                const v = e.target.value;
                mutate((d) => {
                  if (v.startsWith("int:")) d.setIn(["triggers", i], { integration: v.slice(4), event: "" });
                  else d.setIn(["triggers", i], v === "cron" ? { type: "cron", cron: "0 * * * *" } : { type: v });
                });
              }}
            >
              <option value="manual">manual</option>
              <option value="cron">cron</option>
              {integrations
                .filter((x) => Object.keys(x.event_details ?? {}).length)
                .map((x) => (
                  <option key={x.name} value={`int:${x.name}`}>
                    {x.name}
                  </option>
                ))}
            </select>
            {t.type === "cron" && (
              <input aria-label="Cron expression" value={t.cron ?? ""} onChange={(e) => update(["triggers", i, "cron"], e.target.value)} />
            )}
            {t.integration && (
              <>
                <select aria-label="Event" value={t.event ?? ""} onChange={(e) => update(["triggers", i, "event"], e.target.value)}>
                  <option value="">choose an event…</option>
                  {Object.values(integrations.find((x) => x.name === t.integration)?.event_details ?? {}).map((ev) => (
                    <option key={ev.event} value={ev.event} title={ev.description}>
                      {ev.event}
                    </option>
                  ))}
                </select>
                <input
                  aria-label="Filter expression"
                  placeholder="filter, e.g. trigger.base_branch == 'main'"
                  value={t.filter ?? ""}
                  onChange={(e) => update(["triggers", i, "filter"], e.target.value)}
                />
              </>
            )}
            <button type="button" className="ghost" onClick={() => mutate((d) => d.deleteIn(["triggers", i]))} aria-label={`Remove trigger ${i + 1}`}>
              Remove
            </button>
          </div>
        ))}
        <button type="button" onClick={() => mutate((d) => (d.hasIn(["triggers"]) ? d.addIn(["triggers"], { type: "manual" }) : d.setIn(["triggers"], [{ type: "manual" }])))}>
          Add trigger
        </button>
      </fieldset>

      <ChecksFields
        checks={(getIn<unknown[]>(doc, ["checks"]) ?? []) as CheckEntry[]}
        integrations={integrations}
        triggers={triggers}
        update={update}
        mutate={mutate}
      />

      {n > 1 && (
        <div className="steps-head">
          <h3 className="h4">Steps ({n})</h3>
          <button type="button" className="ghost" onClick={() => fold(allCollapsed ? new Set() : new Set(ids.map((_, i) => keyOf(i))))}>
            {allCollapsed ? "Expand all" : "Collapse all"}
          </button>
        </div>
      )}
      {Array.from({ length: n }, (_, i) => {
        const p = (k: string) => ["steps", i, k];
        const uses = String(getIn(doc, p("uses")) ?? "");
        const isUses = doc.hasIn(p("uses"));
        const kind = isUses
          ? "uses"
          : doc.hasIn(p("approval"))
            ? "approval"
            : doc.hasIn(p("wait"))
              ? "wait"
              : doc.hasIn(p("agent"))
                ? "agent"
                : doc.hasIn(p("call"))
                  ? "call"
                  : doc.hasIn(p("await"))
                    ? "await"
                    : doc.hasIn(p("bot"))
                      ? "bot"
                      : "image";
        const pauses = kind === "approval" || kind === "wait" || kind === "await";
        const aw = (k: string) => ["steps", i, "await", k];
        const awaitIntg = String(getIn(doc, aw("integration")) ?? "");
        const action = actions.get(uses);
        const needs = (getIn<string[]>(doc, p("needs")) ?? []) as string[];
        const key = keyOf(i);
        const closed = collapsed.has(key);
        const body = `${uid}-body-${i}`;
        const bad = stepIssues(issues, i);
        return (
          <fieldset key={i} id={`${uid}-step-${key}`} className={closed ? "step-card collapsed" : "step-card"}>
            <legend>
              <button type="button" className="step-toggle" aria-expanded={!closed} aria-controls={body} onClick={() => toggle(key)}>
                <Icon name="chevron" />
                <span className="step-name">Step {ids[i] || i + 1}</span>
                <span className="step-summary">{stepSummary(getIn(doc, ["steps", i]))}</span>
              </button>
              {bad > 0 && <span className="badge failed">{bad === 1 ? "1 issue" : `${bad} issues`}</span>}
            </legend>
            {!closed && (
              <div id={body} className="step-body">
                <Field label="Id">
                  <input value={ids[i]} onChange={(e) => update(p("id"), e.target.value)} />
                </Field>
                <Field label="Kind">
                  <select
                    value={kind}
                    onChange={(e) =>
                      mutate((d) => {
                        // Each form has its own fields; switching drops the old ones.
                        for (const k of ["image", "command", "env", "outputs", "uses", "input", "approval", "wait", "agent", "call", "await", "bot", "repository"]) d.deleteIn(["steps", i, k]);
                        if (e.target.value === "approval" || e.target.value === "wait" || e.target.value === "await") d.deleteIn(["steps", i, "retry"]);
                        if (e.target.value === "wait") d.deleteIn(["steps", i, "timeout"]);
                        if (e.target.value === "uses") d.setIn(["steps", i, "uses"], [...actions.keys()][0] ?? "webhook.post");
                        else if (e.target.value === "approval") d.setIn(["steps", i, "approval"], { message: "Continue?" });
                        else if (e.target.value === "wait") d.setIn(["steps", i, "wait"], "10m");
                        else if (e.target.value === "agent") d.setIn(["steps", i, "agent"], { prompt: "Describe the task for the agent." });
                        else if (e.target.value === "call") d.setIn(["steps", i, "call"], { workflow: workflows.find((w) => w.callable)?.name ?? "" });
                        else if (e.target.value === "bot") d.setIn(["steps", i, "bot"], { name: "", message: "Describe the task for the bot." });
                        else if (e.target.value === "await") {
                          d.setIn(["steps", i, "await"], { integration: "github", event: "check_suite.completed", key: "", match: "event.head_sha" });
                          if (!d.hasIn(["steps", i, "timeout"])) d.setIn(["steps", i, "timeout"], "2h");
                        }
                        else d.setIn(["steps", i, "image"], "mirror.gcr.io/library/alpine:3.24");
                      })
                    }
                  >
                    <option value="image">image (container)</option>
                    <option value="agent">agent (an agent CLI does the task)</option>
                    <option value="uses">uses (integration action)</option>
                    <option value="call">call (run another workflow)</option>
                    <option value="bot">bot (ask a bot and wait for its reply)</option>
                    <option value="approval">approval (a person decides)</option>
                    <option value="wait">wait (pause for a time)</option>
                    <option value="await">await (wait for an integration event)</option>
                  </select>
                </Field>
                {kind === "approval" ? (
                  <Field label="Message" hint="Shown to the approver; may use ${{ trigger.* }} and ${{ steps.*.outputs.* }}">
                    <textarea
                      rows={2}
                      value={String(getIn(doc, ["steps", i, "approval", "message"]) ?? "")}
                      onChange={(e) => update(["steps", i, "approval", "message"], e.target.value || undefined)}
                    />
                  </Field>
                ) : kind === "wait" ? (
                  <Field label="Duration" hint="e.g. 30m or 2h (at most 720h)">
                    <input value={String(getIn(doc, p("wait")) ?? "")} onChange={(e) => update(p("wait"), e.target.value)} />
                  </Field>
                ) : kind === "agent" ? (
                  <AgentFields
                    profiles={agentProfiles}
                    profile={String(getIn(doc, ["steps", i, "agent", "profile"]) ?? "")}
                    prompt={String(getIn(doc, ["steps", i, "agent", "prompt"]) ?? "")}
                    params={(getIn<Record<string, unknown>>(doc, ["steps", i, "agent", "params"]) ?? {}) as Record<string, unknown>}
                    memory={getIn(doc, ["steps", i, "agent", "memory"]) !== false}
                    env={(getIn<KV>(doc, p("env")) ?? {}) as KV}
                    outputs={(getIn<KV>(doc, p("outputs")) ?? {}) as KV}
                    untrusted={(getIn<KV>(doc, ["steps", i, "agent", "untrusted"]) ?? {}) as KV}
                    update={(k, v) => update(["steps", i, "agent", ...k], v)}
                    updateStep={(k, v) => update(p(k), v)}
                  />
                ) : kind === "call" ? (
                  <CallFields
                    workflows={workflows}
                    self={String(getIn(doc, ["name"]) ?? "")}
                    workflow={String(getIn(doc, ["steps", i, "call", "workflow"]) ?? "")}
                    input={(getIn<Record<string, unknown>>(doc, ["steps", i, "call", "input"]) ?? {}) as Record<string, unknown>}
                    update={(k, v) => update(["steps", i, "call", ...k], v)}
                  />
                ) : kind === "bot" ? (
                  <>
                    <Field label="Bot" hint="the bot's name (icaro bot ls)">
                      <input value={String(getIn(doc, ["steps", i, "bot", "name"]) ?? "")} onChange={(e) => update(["steps", i, "bot", "name"], e.target.value)} />
                    </Field>
                    <Field label="Thread key" hint="optional: reuse one thread across runs; empty opens a new thread each time">
                      <input value={String(getIn(doc, ["steps", i, "bot", "thread"]) ?? "")} onChange={(e) => update(["steps", i, "bot", "thread"], e.target.value || undefined)} />
                    </Field>
                    <Field label="Message" hint="may use ${{ trigger.* }} and ${{ steps.*.outputs.* }}; the bot sees it as untrusted text">
                      <textarea
                        rows={4}
                        value={String(getIn(doc, ["steps", i, "bot", "message"]) ?? "")}
                        onChange={(e) => update(["steps", i, "bot", "message"], e.target.value)}
                      />
                    </Field>
                  </>
                ) : kind === "await" ? (
                  <>
                    <Field label="Integration">
                      <select
                        value={awaitIntg}
                        onChange={(e) =>
                          mutate((d) => {
                            d.setIn(aw("integration"), e.target.value);
                            d.setIn(aw("event"), "");
                          })
                        }
                      >
                        {!integrations.some((x) => x.name === awaitIntg) && <option value={awaitIntg}>{awaitIntg || "choose…"}</option>}
                        {integrations
                          .filter((x) => Object.keys(x.event_details ?? {}).length)
                          .map((x) => (
                            <option key={x.name} value={x.name}>
                              {x.name}
                            </option>
                          ))}
                      </select>
                    </Field>
                    <Field label="Event">
                      <select value={String(getIn(doc, aw("event")) ?? "")} onChange={(e) => update(aw("event"), e.target.value)}>
                        <option value="">choose an event…</option>
                        {Object.values(integrations.find((x) => x.name === awaitIntg)?.event_details ?? {}).map((ev) => (
                          <option key={ev.event} value={ev.event} title={ev.description}>
                            {ev.event}
                          </option>
                        ))}
                      </select>
                    </Field>
                    <Field label="Key" hint="Rendered when the step starts, e.g. ${{ steps.push.outputs.sha }}">
                      <input value={String(getIn(doc, aw("key")) ?? "")} onChange={(e) => update(aw("key"), e.target.value)} />
                    </Field>
                    <Field label="Match" hint="Over the event; must equal the key, e.g. event.head_sha">
                      <input value={String(getIn(doc, aw("match")) ?? "")} onChange={(e) => update(aw("match"), e.target.value)} />
                    </Field>
                    <Field label="Filter" hint="Optional, e.g. event.conclusion != 'neutral'">
                      <input value={String(getIn(doc, aw("filter")) ?? "")} onChange={(e) => update(aw("filter"), e.target.value || undefined)} />
                    </Field>
                  </>
                ) : isUses ? (
                  <>
                    <Field label="Action">
                      <select value={uses} onChange={(e) => update(p("uses"), e.target.value)}>
                        {!action && <option value={uses}>{uses || "choose…"}</option>}
                        {[...actions.values()].map((a) => (
                          <option key={a.ref} value={a.ref} title={a.description}>
                            {a.ref}
                          </option>
                        ))}
                      </select>
                    </Field>
                    {action ? (
                      Object.entries(action.inputs).map(([name, info]) => (
                        <Field key={name} label={`${name}${info.required ? " *" : ""}`} hint={info.description}>
                          <input
                            value={toText(getIn(doc, ["steps", i, "input", name]))}
                            placeholder={info.default !== undefined ? String(info.default) : info.type}
                            onChange={(e) => update(["steps", i, "input", name], fromText(e.target.value, info.type))}
                          />
                        </Field>
                      ))
                    ) : (
                      <p className="muted">Unknown action: install its integration to get a typed form.</p>
                    )}
                  </>
                ) : (
                  <>
                    <Field label="Image">
                      <input value={String(getIn(doc, p("image")) ?? "")} onChange={(e) => update(p("image"), e.target.value)} />
                    </Field>
                    <Field label="Command">
                      <textarea rows={3} value={String(getIn(doc, p("command")) ?? "")} onChange={(e) => update(p("command"), e.target.value)} />
                    </Field>
                    <KVEditor label="Environment" value={(getIn<KV>(doc, p("env")) ?? {}) as KV} onChange={(v) => update(p("env"), Object.keys(v).length ? v : undefined)} />
                    <KVEditor
                      label="Outputs"
                      hint="name → capture: json:<path>, stdout, stdout:last-line or file:<path>"
                      value={(getIn<KV>(doc, p("outputs")) ?? {}) as KV}
                      onChange={(v) => update(p("outputs"), Object.keys(v).length ? v : undefined)}
                    />
                  </>
                )}
                <Field label="Needs">
                  <div className="chips" role="group" aria-label="Needs">
                    {ids
                      .filter((id, j) => j !== i && id)
                      .map((id) => (
                        <label key={id} className="chip">
                          <input
                            type="checkbox"
                            checked={needs.includes(id)}
                            onChange={(e) => update(p("needs"), e.target.checked ? [...needs, id] : needs.filter((x) => x !== id))}
                          />
                          {id}
                        </label>
                      ))}
                  </div>
                </Field>
                <Field label="When" hint="e.g. steps.build.outputs.changed == true">
                  <input value={String(getIn(doc, p("when")) ?? "")} onChange={(e) => update(p("when"), e.target.value)} />
                </Field>
                <div className="row">
                  {kind !== "wait" && (
                    <Field
                      label={kind === "approval" || kind === "await" || kind === "bot" ? "Deadline" : "Timeout"}
                      hint={
                        kind === "approval"
                          ? "undecided after this, it fails"
                          : kind === "await"
                            ? "required, at most 720h; with no event by then, it fails"
                            : kind === "call"
                              ? "the child run is cancelled after this"
                              : kind === "bot"
                                ? "optional; the delivery is cancelled after this"
                                : undefined
                      }
                    >
                      <input placeholder={kind === "approval" ? "24h" : kind === "await" ? "2h" : "10m"} value={String(getIn(doc, p("timeout")) ?? "")} onChange={(e) => update(p("timeout"), e.target.value)} />
                    </Field>
                  )}
                  {(kind === "image" || kind === "uses" || kind === "agent") && (
                    <Field label="Recoveries" hint="when the last attempt fails, an agent may fix the workspace and retry, at most this many times (ADR 0063)">
                      <input
                        type="number"
                        min={0}
                        max={3}
                        value={getIn(doc, p("recover")) === undefined ? "" : String(getIn(doc, [...p("recover"), "max"]) ?? 1)}
                        onChange={(e) => {
                          const v = e.target.value === "" || e.target.value === "0" ? undefined : Number(e.target.value);
                          mutate((d) => (v === undefined ? d.deleteIn(p("recover")) : d.setIn([...p("recover"), "max"], v)));
                        }}
                      />
                    </Field>
                  )}
                  {!pauses && (
                    <Field label="Retry">
                      <input
                        type="number"
                        min={0}
                        max={5}
                        value={String(getIn(doc, p("retry")) ?? "")}
                        onChange={(e) => update(p("retry"), e.target.value === "" ? undefined : Number(e.target.value))}
                      />
                    </Field>
                  )}
                </div>
                <button type="button" className="ghost danger" onClick={() => mutate((d) => d.deleteIn(["steps", i]))}>
                  Remove step
                </button>
              </div>
            )}
          </fieldset>
        );
      })}
      <button
        type="button"
        onClick={() =>
          mutate((d) => {
            const step = { id: `step-${n + 1}`, image: "mirror.gcr.io/library/alpine:3.24", command: "echo hello" };
            if (d.hasIn(["steps"])) d.addIn(["steps"], step);
            else d.setIn(["steps"], [step]);
          })
        }
      >
        Add step
      </button>
    </form>
  );
}

// CallFields edits a call step (ADR 0038): the callee among the callable
// workflows, and its input, one field per trigger.* field it reads. The
// step's outputs are the callee's workflow outputs.
interface CheckEntry {
  integration?: string;
  reporter?: string;
  name?: string;
  target?: Record<string, string>;
  steps?: string[];
  summary?: string;
  annotations?: string;
  rerun?: boolean;
}

// ChecksFields edits the workflow's checks block (ADR 0061): which
// integration and reporter report the run to its commit, and the target
// fields that reporter needs, prefilled from the trigger's event fields.
function ChecksFields(props: {
  checks: CheckEntry[];
  integrations: IntegrationInfo[];
  triggers: Record<string, string>[];
  update: (path: (string | number)[], value: unknown) => void;
  mutate: (fn: (d: ReturnType<typeof parse>) => void) => void;
}) {
  const { checks, integrations, triggers, update, mutate } = props;
  const reporting = integrations.filter((x) => Object.keys(x.reporter_details ?? {}).length);
  const eventsOf = (integ: string): EventInfo[] =>
    triggers
      .filter((t) => t.integration === integ && t.event)
      .map((t) => integrations.find((x) => x.name === integ)?.event_details?.[t.event])
      .filter((e): e is EventInfo => !!e);
  const fresh = (integ: string): CheckEntry => {
    const rep = defaultReporter(integrations.find((x) => x.name === integ)?.reporter_details);
    return { integration: integ, name: "icaro / ${{ workflow.name }}", target: rep ? suggestTarget(rep, eventsOf(integ)) : {} };
  };
  if (reporting.length === 0 && checks.length === 0) return null;
  return (
    <fieldset>
      <legend>Commit checks</legend>
      {checks.length === 0 && <p className="muted">No checks: the run is not reported to the commit it is about.</p>}
      {checks.map((c, i) => {
        const info = integrations.find((x) => x.name === c.integration);
        const reporters = info?.reporter_details ?? {};
        const rep = c.reporter ? reporters[c.reporter] : defaultReporter(reporters);
        const p = (k: string) => ["checks", i, k];
        return (
          <div className="check-entry" key={i}>
            <div className="row">
              <select
                aria-label={`Check ${i + 1} integration`}
                value={c.integration ?? ""}
                onChange={(e) => mutate((d) => d.setIn(["checks", i], fresh(e.target.value)))}
              >
                {!reporting.some((x) => x.name === c.integration) && <option value={c.integration ?? ""}>{c.integration || "choose…"}</option>}
                {reporting.map((x) => (
                  <option key={x.name}>{x.name}</option>
                ))}
              </select>
              <select aria-label={`Check ${i + 1} reporter`} value={c.reporter ?? ""} onChange={(e) => update(p("reporter"), e.target.value)}>
                <option value="">default{defaultReporter(reporters) ? ` (${defaultReporter(reporters)?.name})` : ""}</option>
                {Object.values(reporters).map((r) => (
                  <option key={r.name} value={r.name} title={r.description}>
                    {r.name}
                  </option>
                ))}
              </select>
              <button type="button" className="ghost" onClick={() => mutate((d) => d.deleteIn(["checks", i]))} aria-label={`Remove check ${i + 1}`}>
                Remove
              </button>
            </div>
            {rep?.description && <p className="muted">{rep.fallback ? `${rep.description} Falls back to ${rep.fallback}.` : rep.description}</p>}
            <Field label="Name" hint="the check's label on the provider">
              <input value={c.name ?? ""} onChange={(e) => update(p("name"), e.target.value)} />
            </Field>
            {Object.entries(rep?.target ?? {})
              .sort(([a], [b]) => a.localeCompare(b))
              .map(([k, f]) => (
                <Field key={k} label={`Target ${k}${f.required ? "" : " (optional)"}`} hint={f.description}>
                  <input value={c.target?.[k] ?? ""} onChange={(e) => update(["checks", i, "target", k], e.target.value)} />
                </Field>
              ))}
            <Field label="Summary" hint="Markdown added when the run ends; may read steps.*">
              <textarea rows={2} value={c.summary ?? ""} onChange={(e) => update(p("summary"), e.target.value)} />
            </Field>
            {(rep?.annotations ?? 0) > 0 && (
              <Field label="Annotations" hint={`a list of {path, start_line, end_line, level, title, message}, up to ${rep?.annotations}`}>
                <input
                  placeholder="${{ fromJSON(steps.lint.outputs.annotations) }}"
                  value={c.annotations ?? ""}
                  onChange={(e) => update(p("annotations"), e.target.value)}
                />
              </Field>
            )}
            {rep?.rerun && (
              <label className="check">
                <input type="checkbox" checked={!!c.rerun} onChange={(e) => update(p("rerun"), e.target.checked || undefined)} /> Re-run on the provider
                reruns the run
              </label>
            )}
          </div>
        );
      })}
      {reporting.length > 0 && (
        <button
          type="button"
          onClick={() => mutate((d) => (d.hasIn(["checks"]) ? d.addIn(["checks"], fresh(reporting[0].name)) : d.setIn(["checks"], [fresh(reporting[0].name)])))}
        >
          Add check
        </button>
      )}
    </fieldset>
  );
}

function CallFields(props: {
  workflows: WorkflowInfo[];
  self: string;
  workflow: string;
  input: Record<string, unknown>;
  update: (path: string[], v: unknown) => void;
}) {
  const { workflows, self, workflow, input, update } = props;
  const callable = workflows.filter((w) => w.callable && w.name !== self);
  const chosen = workflows.find((w) => w.name === workflow);
  const required = chosen?.trigger_fields?.required ?? [];
  const optional = chosen?.trigger_fields?.optional ?? [];
  const extra = Object.keys(input).filter((k) => !required.includes(k) && !optional.includes(k));
  return (
    <>
      <Field label="Workflow" hint="a workflow with a call trigger; it runs as a child run">
        <select value={workflow} onChange={(e) => update(["workflow"], e.target.value)}>
          {!chosen && <option value={workflow}>{workflow || "choose…"}</option>}
          {chosen && !chosen.callable && <option value={workflow}>{workflow} (not callable)</option>}
          {callable.map((w) => (
            <option key={w.name} value={w.name} title={w.description}>
              {w.name}
            </option>
          ))}
        </select>
      </Field>
      {callable.length === 0 && (
        <p className="muted">No workflow is callable yet: give one a <code>- type: call</code> trigger.</p>
      )}
      {[...required, ...optional, ...extra].map((k) => (
        <Field key={k} label={`${k}${required.includes(k) ? " *" : ""}`} hint={extra.includes(k) ? `${workflow} does not read trigger.${k}` : `trigger.${k} of the child`}>
          <input value={toText(input[k])} onChange={(e) => update(["input", k], fromText(e.target.value, "string"))} />
        </Field>
      ))}
      {chosen && (
        <p className="muted small">
          Outputs: {chosen.outputs?.length ? chosen.outputs.map((o) => `steps.<id>.outputs.${o}`).join(", ") : "none (declare them under the callee's outputs)"}
        </p>
      )}
    </>
  );
}

// AgentFields edits an agent step (ADR 0037): the profile among the
// operator's workflows.agent_profiles, the prompt, the harness's params,
// memory, env and outputs. The agent's final answer is outputs.result.
function AgentFields(props: {
  profiles: AgentProfileInfo[];
  profile: string;
  prompt: string;
  params: Record<string, unknown>;
  memory: boolean;
  env: KV;
  outputs: KV;
  untrusted: KV;
  update: (path: string[], v: unknown) => void;
  updateStep: (key: string, v: unknown) => void;
}) {
  const { profiles, profile, prompt, params, memory, env, outputs, untrusted, update, updateStep } = props;
  const chosen = profiles.find((x) => x.name === profile) ?? (profile ? undefined : profiles[0]);
  if (profiles.length === 0) {
    return (
      <p className="notice warn" role="status">
        Agent steps are off: no profile is listed in <code>workflows.agent_profiles</code>. An operator enables them in the config.
      </p>
    );
  }
  return (
    <>
      <Field label="Profile" hint="its login, egress allowlist and credentials are what the agent gets">
        <select value={profile} onChange={(e) => update(["profile"], e.target.value || undefined)}>
          <option value="">{`default (${profiles[0].name})`}</option>
          {profile && !profiles.some((x) => x.name === profile) && <option value={profile}>{profile} (not listed)</option>}
          {profiles.map((x) => (
            <option key={x.name} value={x.name}>
              {x.name} ({x.agent})
            </option>
          ))}
        </select>
      </Field>
      <Field label="Prompt" hint="fed on stdin; may use ${{ steps.*.outputs.* }} and ${{ trigger.* }}, never secrets">
        <textarea rows={5} value={prompt} onChange={(e) => update(["prompt"], e.target.value)} />
      </Field>
      {(chosen?.params ?? []).map((pp) => {
        const v = params[pp.name];
        const set = (val: unknown) => update(["params", pp.name], val === "" ? undefined : val);
        return (
          <Field key={pp.name} label={pp.name} hint={pp.description}>
            {pp.type === "bool" ? (
              <input type="checkbox" checked={v === true} onChange={(e) => set(e.target.checked || undefined)} />
            ) : pp.type === "enum" ? (
              <select value={String(v ?? "")} onChange={(e) => set(e.target.value)}>
                <option value="">(CLI default)</option>
                {(pp.enum ?? []).map((o) => (
                  <option key={o}>{o}</option>
                ))}
              </select>
            ) : pp.type === "int" ? (
              <input type="number" min={pp.min} value={v === undefined ? "" : String(v)} onChange={(e) => set(e.target.value === "" ? "" : Number(e.target.value))} />
            ) : (
              <input value={String(v ?? "")} placeholder="(CLI default)" onChange={(e) => set(e.target.value)} />
            )}
          </Field>
        );
      })}
      <Field label="Memory" hint="the project memory tools, scoped by the daemon">
        <input type="checkbox" checked={memory} onChange={(e) => update(["memory"], e.target.checked ? undefined : false)} />
      </Field>
      <KVEditor
        label="Untrusted input"
        hint="text from outside, such as ${{ trigger.body }}: each is wrapped in an untrusted-data envelope after the prompt"
        value={untrusted}
        onChange={(v) => update(["untrusted"], Object.keys(v).length ? v : undefined)}
      />
      <KVEditor label="Environment" hint="pass secrets the agent needs here, not in the prompt" value={env} onChange={(v) => updateStep("env", Object.keys(v).length ? v : undefined)} />
      <KVEditor
        label="Outputs"
        hint="besides the built-in result: name → json:<path> from /icaro/output.json, or file:<path>"
        value={outputs}
        onChange={(v) => updateStep("outputs", Object.keys(v).length ? v : undefined)}
      />
    </>
  );
}

function toText(v: unknown): string {
  if (v === undefined || v === null) return "";
  return typeof v === "string" ? v : JSON.stringify(v);
}

function fromText(s: string, type: string): unknown {
  if (s === "") return undefined;
  if (s.includes("${{")) return s;
  if (type === "number" && !isNaN(Number(s))) return Number(s);
  if (type === "boolean" && (s === "true" || s === "false")) return s === "true";
  if (type === "object" || type === "array") {
    try {
      return JSON.parse(s);
    } catch {
      return s;
    }
  }
  return s;
}

// Field labels a control; the hint is linked with aria-describedby so it
// is announced as a description, not as part of the name.
function Field({ label, hint, children }: { label: string; hint?: string; children: React.ReactElement<{ "aria-describedby"?: string }> }) {
  const id = useId();
  const control = hint ? cloneElement(children, { "aria-describedby": id }) : children;
  return (
    <div className="field">
      <label>
        <span className="label">{label}</span>
        {control}
      </label>
      {hint && (
        <span className="hint" id={id}>
          {hint}
        </span>
      )}
    </div>
  );
}

function KVEditor({ label, value, onChange, hint }: { label: string; value: KV; onChange: (v: KV) => void; hint?: string }) {
  const entries = Object.entries(value);
  const set = (rows: [string, string][]) => onChange(Object.fromEntries(rows.filter(([k]) => k !== "")));
  return (
    <div className="field">
      <span className="label">{label}</span>
      {entries.map(([k, v], i) => (
        <div className="row" key={i}>
          <input aria-label={`${label} name ${i + 1}`} value={k} onChange={(e) => set(entries.map((r, j) => (j === i ? [e.target.value, r[1]] : r)))} />
          <input aria-label={`${label} value ${i + 1}`} value={v} onChange={(e) => set(entries.map((r, j) => (j === i ? [r[0], e.target.value] : r)))} />
          <button type="button" className="ghost" aria-label={`Remove ${k}`} onClick={() => set(entries.filter((_, j) => j !== i))}>
            ×
          </button>
        </div>
      ))}
      <button type="button" className="ghost" onClick={() => set([...entries, [`KEY_${entries.length + 1}`, ""]])}>
        Add
      </button>
      {hint && <span className="hint">{hint}</span>}
    </div>
  );
}
