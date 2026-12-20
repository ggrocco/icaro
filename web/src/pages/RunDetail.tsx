import { useEffect, useMemo, useRef, useState } from "react";
import { api, appendLog, subscribeRun, terminal, type RunCheck, type RunInfo, type StepInfo, type StepLog } from "../api";
import { checkLink, checkNote, checkState, checksSettling } from "../checks";
import { RunGraph } from "../components/lazy";
import { Deadline, ErrorBox, Loading, PageHeader, Status, When, duration } from "../components/common";
import { Icon } from "../components/icons";
import { go, href } from "../router";
import { parse } from "../yamldoc";

// RunDetail renders the run against its pinned workflow version and
// follows it over SSE: status and logs update without polling.
export function RunDetail({ id }: { id: string }) {
  const [run, setRun] = useState<RunInfo | undefined>();
  const [error, setError] = useState<Error | undefined>();
  const [yaml, setYaml] = useState<string | undefined>();
  const [selected, setSelected] = useState<string | undefined>();
  const [logs, setLogs] = useState<Record<string, StepLog>>({});
  const [live, setLive] = useState(false);
  const logRef = useRef<HTMLPreElement>(null);
  // Once the stream reports the final state, late responses (e.g. to a
  // Cancel click) must not overwrite it with an earlier status.
  const finalRef = useRef(false);
  const settleRef = useRef(0);
  const apply = (r: RunInfo, final = false) => {
    if (finalRef.current && !final) return;
    if (final || terminal(r.status)) finalRef.current = true;
    setRun(r);
  };

  useEffect(() => {
    let closed = false;
    finalRef.current = false;
    settleRef.current = 0;
    api
      .getRun(id)
      .then((r) => {
        if (closed) return;
        apply(r);
        return api.version(r.workflow, r.version).then((v) => !closed && setYaml(v.yaml));
      })
      .catch(setError);
    const stop = subscribeRun(
      id,
      (e) => {
        if (e.type === "status") {
          apply(e.run, e.final);
          setLive(!e.final);
          if (e.final) return;
        } else if (e.type === "step") {
          if (finalRef.current) return;
          setRun((r) => r && { ...r, steps: r.steps?.map((s) => (s.id === e.step ? { ...s, status: e.status, attempt: e.attempt || s.attempt } : s)) });
          // A step event carries no approval; load it to show the request.
          if (e.status === "waiting") api.getRun(id).then((r) => apply(r)).catch(setError);
        } else {
          setLogs((l) => appendLog(l, e));
        }
        setLive(true);
      },
      () => setLive(false),
    );
    return () => {
      closed = true;
      stop();
    };
  }, [id]);

  // A finished run's checks get their final report just after its last
  // event; fetch the run a few more times until they show it.
  useEffect(() => {
    if (!run || !checksSettling(run) || settleRef.current >= 20) return;
    const t = setTimeout(() => {
      settleRef.current++;
      api
        .getRun(id)
        .then((r) => apply(r, true))
        .catch(() => {});
    }, 3000);
    return () => clearTimeout(t);
  }, [run, id]);

  useEffect(() => {
    logRef.current?.scrollTo({ top: logRef.current.scrollHeight });
  }, [logs, selected]);

  const spec = useMemo(() => {
    if (!yaml) return undefined;
    const d = parse(yaml);
    return d.errors.length ? undefined : d.toJS();
  }, [yaml]);

  if (error) return <ErrorBox error={error} />;
  if (!run) return <Loading what="run" />;
  // Until the person picks one, show the step that needs attention: the
  // first that failed, waits or runs.
  const focus = selected ?? ["failed", "waiting", "running"].map((st) => run.steps?.find((s) => s.status === st)).find(Boolean)?.id;
  const step = run.steps?.find((s) => s.id === focus);
  const took = duration(run.started_at, run.finished_at);

  return (
    <section aria-labelledby="run-title">
      <PageHeader
        id="run-title"
        title={
          <>
            Run <code>{run.id.slice(-10)}</code> <Status status={run.status} />
          </>
        }
      >
        {!terminal(run.status) && (
          <button className="danger" onClick={() => api.cancel(run.id).then((r) => apply(r)).catch(setError)}>
            <Icon name="stop" />
            Cancel
          </button>
        )}
        {terminal(run.status) && (
          <button onClick={() => api.rerun(run).then((r) => go("runs", r.id)).catch(setError)}>
            <Icon name="rerun" />
            Re-run
          </button>
        )}
      </PageHeader>
      <div className="meta">
        <span>
          <Icon name="workflows" />
          <a href={href("workflows", run.workflow)}>{run.workflow}</a> <span className="version">v{run.version}</span>
        </span>
        <span>
          Trigger <strong>{run.trigger_kind}</strong>
        </span>
        {run.concurrency_key && (
          <span title="Runs with the same key follow the workflow's concurrency policy together">
            Key <code>{run.concurrency_key}</code>
          </span>
        )}
        {run.rerun_of && (
          <span>
            Re-run of <a href={href("runs", run.rerun_of)}>{run.rerun_of.slice(-10)}</a>
          </span>
        )}
        {run.parent_run_id && (
          <span>
            Called by <a href={href("runs", run.parent_run_id)}>{run.parent_run_id.slice(-10)}</a>
            {run.root_run_id && run.root_run_id !== run.parent_run_id && (
              <>
                {" "}
                · root <a href={href("runs", run.root_run_id)}>{run.root_run_id.slice(-10)}</a>
              </>
            )}
          </span>
        )}
        <span>
          Started <strong>{run.started_at ? <When ts={run.started_at} /> : "not yet"}</strong>
        </span>
        {run.finished_at && (
          <span>
            Finished <strong><When ts={run.finished_at} /></strong>
          </span>
        )}
        {took && (
          <span>
            Took <strong>{took}</strong>
          </span>
        )}
        <span aria-live="polite" className={live ? "live" : undefined}>
          {live ? "Live" : ""}
        </span>
      </div>
      {run.error && <div className="notice error">{run.error}</div>}
      {(run.steps ?? [])
        .filter((s) => s.status === "waiting" && s.approval && !s.approval.decision)
        .map((s) => (
          <ApprovalRequest key={s.id} runId={run.id} step={s} onDecided={(r) => apply(r)} />
        ))}
      {(run.steps ?? [])
        .filter((s) => s.status === "waiting" && s.await?.state === "waiting")
        .map((s) => (
          <AwaitRequest key={s.id} runId={run.id} step={s} onDelivered={(r) => apply(r)} />
        ))}
      {spec ? <RunGraph spec={spec} steps={run.steps} selected={focus} onSelect={setSelected} /> : <Loading what="graph" />}
      <div className="split">
        <div className="pane">
          <h2 className="h3">Steps</h2>
          <ul className="steps">
            {(run.steps ?? []).map((s, i, all) => {
              // A skipped or cancelled step never ran; it has no duration.
              const took = s.status === "skipped" || s.status === "cancelled" ? undefined : duration(s.started_at, s.finished_at);
              // Finally steps (ADR 0062) follow the main graph under a heading.
              const first = s.finally && !all[i - 1]?.finally;
              return (
                <li key={s.id}>
                  {first && <h3 className="h4 steps-finally">Finally</h3>}
                  <button className={focus === s.id ? "step active" : "step"} onClick={() => setSelected(s.id)} aria-pressed={focus === s.id}>
                    <Status status={s.status} /> {s.id}
                    {s.attempt > 1 && <span className="muted small"> attempt {s.attempt}</span>}
                    {!!s.recoveries?.length && <span className="muted small"> · recovered {s.recoveries.length}×</span>}
                    {took && <span className="step-time muted small">{took}</span>}
                  </button>
                </li>
              );
            })}
          </ul>
        </div>
        <div className="pane side">
          {!step && <p className="muted card">Select a step to see its outputs and logs.</p>}
          {step && (
            <div className="step-detail">
              <h2 className="h3">
                {step.id} <Status status={step.status} />
              </h2>
              {step.error && <div className="notice error">{step.error}</div>}
              {step.approval && <ApprovalFacts approval={step.approval} />}
              {step.agent && <AgentFacts agent={step.agent} />}
              {step.call && <CallFacts call={step.call} />}
              {step.await && <AwaitFacts await={step.await} />}
              {step.bot && <BotFacts bot={step.bot} />}
              {!!step.recoveries?.length && <Recoveries runId={run.id} step={step} />}
              <dl className="kv">
                <dt>Attempts</dt>
                <dd>{step.attempt}</dd>
                {duration(step.started_at, step.finished_at) && (
                  <>
                    <dt>Took</dt>
                    <dd>{duration(step.started_at, step.finished_at)}</dd>
                  </>
                )}
                {step.exit_code !== undefined && (
                  <>
                    <dt>Exit code</dt>
                    <dd>{step.exit_code}</dd>
                  </>
                )}
              </dl>
              <h3 className="h4">Outputs</h3>
              {Object.keys(step.outputs ?? {}).length ? (
                <pre className="code">{JSON.stringify(step.outputs, null, 2)}</pre>
              ) : (
                <p className="muted small">No outputs.</p>
              )}
              <h3 className="h4">Logs</h3>
              {logs[step.id]?.text || step.log_size ? (
                <pre className="code logs" ref={logRef} aria-live="polite" aria-label={`Logs for ${step.id}`}>
                  {logs[step.id]?.text || "…"}
                </pre>
              ) : (
                <p className="muted small" aria-live="polite">
                  {step.status === "running" ? "No output yet." : "No output."}
                </p>
              )}
            </div>
          )}
        </div>
      </div>
      {!!run.checks?.length && <CommitChecks checks={run.checks} />}
    </section>
  );
}

// CommitChecks lists the checks the run reports to its commit (ADR 0061):
// what the forge was last told, and why a check is off or failing.
function CommitChecks({ checks }: { checks: RunCheck[] }) {
  return (
    <div className="commit-checks">
      <h2 className="h3">Commit checks</h2>
      <table>
        <thead>
          <tr>
            <th>Check</th>
            <th>Via</th>
            <th>State</th>
            <th>Note</th>
          </tr>
        </thead>
        <tbody>
          {checks.map((c) => (
            <tr key={`${c.name}/${c.step ?? ""}`}>
              <td>
                {checkLink(c) ? (
                  <a href={checkLink(c)} target="_blank" rel="noopener noreferrer">
                    {c.name}
                  </a>
                ) : (
                  c.name
                )}
              </td>
              <td>
                <code>{`${c.integration}.${c.reporter}`}</code>
              </td>
              <td>
                <Status status={checkState(c)} />
              </td>
              <td className={c.off || c.error ? "error-text" : "muted"}>{checkNote(c)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// ApprovalRequest asks for a decision on a waiting approval step. A
// rejection needs a reason; it becomes the step's error.
function ApprovalRequest({ runId, step, onDecided }: { runId: string; step: StepInfo; onDecided: (r: RunInfo) => void }) {
  const [comment, setComment] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | undefined>();
  const a = step.approval!;
  const decide = (approve: boolean) => {
    setBusy(true);
    setError(undefined);
    api
      .decide(runId, step.id, approve, comment.trim())
      .then(onDecided)
      .catch(setError)
      .finally(() => setBusy(false));
  };
  const label = `approval-${step.id}`;
  return (
    <div className="notice warn approval" role="region" aria-labelledby={label}>
      <h2 className="h3" id={label}>
        Waiting for approval: <code>{step.id}</code>
      </h2>
      <p className="approval-message">{a.message}</p>
      {a.deadline && (
        <p className="muted small">
          Fails if still undecided <Deadline ts={a.deadline} />
        </p>
      )}
      <label className="field">
        <span className="label">Comment</span>
        <textarea rows={2} maxLength={2000} value={comment} onChange={(e) => setComment(e.target.value)} placeholder="Passed to later steps; required to reject" />
      </label>
      {error && <ErrorBox error={error} />}
      <div className="actions">
        <button className="primary" disabled={busy} onClick={() => decide(true)}>
          Approve
        </button>
        <button className="danger" disabled={busy || !comment.trim()} onClick={() => decide(false)} title={comment.trim() ? undefined : "Say why in the comment"}>
          Reject
        </button>
      </div>
    </div>
  );
}

// AwaitRequest shows what a waiting await step waits for and lets a
// person resolve it with a payload, for a daemon its provider cannot
// reach. The daemon checks the fields against the event's declaration.
function AwaitRequest({ runId, step, onDelivered }: { runId: string; step: StepInfo; onDelivered: (r: RunInfo) => void }) {
  const [payload, setPayload] = useState("{}");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | undefined>();
  const a = step.await!;
  const deliver = () => {
    let body: unknown;
    try {
      body = JSON.parse(payload);
    } catch (e) {
      setError(new Error(`The payload is not JSON: ${(e as Error).message}`));
      return;
    }
    if (!body || typeof body !== "object" || Array.isArray(body)) {
      setError(new Error("The payload must be a JSON object of the event's fields."));
      return;
    }
    setBusy(true);
    setError(undefined);
    api
      .deliver(runId, step.id, body as Record<string, unknown>)
      .then(onDelivered)
      .catch(setError)
      .finally(() => setBusy(false));
  };
  const label = `await-${step.id}`;
  return (
    <div className="notice warn approval" role="region" aria-labelledby={label}>
      <h2 className="h3" id={label}>
        Waiting for <code>{`${a.integration}.${a.event}`}</code>: <code>{step.id}</code>
      </h2>
      <p>
        Key <code>{a.key}</code>
      </p>
      <p className="muted small">
        Fails if no matching event arrives <Deadline ts={a.deadline} />
      </p>
      <details>
        <summary>Resolve by hand</summary>
        <label className="field">
          <span className="label">Event payload (JSON)</span>
          <textarea rows={4} className="code" spellCheck={false} value={payload} onChange={(e) => setPayload(e.target.value)} />
        </label>
        {error && <ErrorBox error={error} />}
        <div className="actions">
          <button className="primary" disabled={busy} onClick={deliver}>
            Deliver
          </button>
        </div>
      </details>
    </div>
  );
}

function AwaitFacts({ await: a }: { await: NonNullable<StepInfo["await"]> }) {
  return (
    <dl className="kv">
      <dt>Awaits</dt>
      <dd>
        <code>{`${a.integration}.${a.event}`}</code>
      </dd>
      <dt>Key</dt>
      <dd>
        <code>{a.key}</code>
      </dd>
      <dt>State</dt>
      <dd>
        <Status status={a.state} />
      </dd>
      <dt>Deadline</dt>
      <dd>
        <When ts={a.deadline} />
      </dd>
      {a.delivery_id && (
        <>
          <dt>Delivery</dt>
          <dd>
            <code>{a.delivery_id}</code>
          </dd>
        </>
      )}
      {a.actor && (
        <>
          <dt>By</dt>
          <dd>{a.actor}</dd>
        </>
      )}
    </dl>
  );
}

function ApprovalFacts({ approval: a }: { approval: NonNullable<StepInfo["approval"]> }) {
  return (
    <dl className="kv">
      <dt>Request</dt>
      <dd>{a.message}</dd>
      <dt>Decision</dt>
      <dd>{a.decision ? <Status status={a.decision} /> : "pending"}</dd>
      {a.actor && (
        <>
          <dt>By</dt>
          <dd>{a.actor}</dd>
        </>
      )}
      {a.comment && (
        <>
          <dt>Comment</dt>
          <dd>{a.comment}</dd>
        </>
      )}
      {a.decided_at && (
        <>
          <dt>Decided</dt>
          <dd>
            <When ts={a.decided_at} />
          </dd>
        </>
      )}
    </dl>
  );
}

// CallFacts links a call step to the child run it started (ADR 0038);
// the child keeps its own logs.
function CallFacts({ call: c }: { call: NonNullable<StepInfo["call"]> }) {
  return (
    <dl className="kv" aria-label="Call step">
      <dt>Workflow</dt>
      <dd>
        <a href={href("workflows", c.workflow)}>{c.workflow}</a>
        {c.version ? <span className="version"> v{c.version}</span> : null}
      </dd>
      <dt>Child run</dt>
      <dd>
        {c.run_id ? (
          <>
            <a href={href("runs", c.run_id)}>{c.run_id.slice(-10)}</a> {c.status && <Status status={c.status} />}
          </>
        ) : (
          <span className="muted">not started</span>
        )}
      </dd>
    </dl>
  );
}

// BotFacts shows the bot a bot step messages and the delivery its latest
// attempt posted (ADR 0052); the bot keeps the conversation.
function BotFacts({ bot: b }: { bot: NonNullable<StepInfo["bot"]> }) {
  return (
    <dl className="kv" aria-label="Bot step">
      <dt>Bot</dt>
      <dd>{b.bot}</dd>
      {b.thread && (
        <>
          <dt>Thread key</dt>
          <dd>
            <code>{b.thread}</code>
          </dd>
        </>
      )}
      <dt>Delivery</dt>
      <dd>
        {b.delivery_id ? (
          <>
            <code>{b.delivery_id}</code> {b.status && <Status status={b.status} />}
          </>
        ) : (
          <span className="muted">not posted</span>
        )}
      </dd>
      {b.thread_id && (
        <>
          <dt>Thread</dt>
          <dd>
            <code>{b.thread_id}</code>
          </dd>
        </>
      )}
    </dl>
  );
}

// Recoveries lists the agent turns that decided whether a failed step was
// retried (ADR 0062), oldest first, each with a link to its log.
function Recoveries({ runId, step }: { runId: string; step: StepInfo }) {
  return (
    <div aria-label="Recoveries">
      <h3 className="h4">Recoveries</h3>
      <ol className="recoveries">
        {step.recoveries!.map((r, i) => (
          <li key={i}>
            After attempt {r.attempt}: <Status status={r.decision === "retry" ? "retry" : "failed"} /> {r.decision}
            {r.at && (
              <span className="muted small">
                {" "}
                <When ts={r.at} />
              </span>
            )}
            {r.note && <p className="recovery-note">{r.note}</p>}
            {r.error && <p className="error-text small">{r.error}</p>}
            {r.log_attempt ? <RecoveryLog runId={runId} step={step.id} attempt={r.log_attempt} /> : null}
          </li>
        ))}
      </ol>
    </div>
  );
}

// RecoveryLog loads a recovery's log when it is opened.
function RecoveryLog({ runId, step, attempt }: { runId: string; step: string; attempt: number }) {
  const [text, setText] = useState<string | undefined>();
  const [error, setError] = useState<Error | undefined>();
  const load = (open: boolean) => {
    if (open && text === undefined) api.stepLogs(runId, step, attempt).then(setText).catch(setError);
  };
  return (
    <details onToggle={(e) => load((e.target as HTMLDetailsElement).open)}>
      <summary className="small">Log</summary>
      {error ? <ErrorBox error={error} /> : <pre className="code logs">{text ?? "…"}</pre>}
    </details>
  );
}

// AgentFacts shows what ran an agent step and what it used (ADR 0037).
function AgentFacts({ agent: a }: { agent: NonNullable<StepInfo["agent"]> }) {
  const u = a.usage;
  const params = Object.entries(a.params ?? {});
  return (
    <>
      <dl className="kv" aria-label="Agent step">
        <dt>Profile</dt>
        <dd>
          {a.profile}
          {a.cli && <span className="muted"> ({a.cli})</span>}
        </dd>
        {a.image_digest && (
          <>
            <dt>Image</dt>
            <dd>
              <code className="small">{a.image_digest}</code>
            </dd>
          </>
        )}
        {params.length > 0 && (
          <>
            <dt>Params</dt>
            <dd>{params.map(([k, v]) => `${k}=${String(v)}`).join(" ")}</dd>
          </>
        )}
        <dt>Memory</dt>
        <dd>{a.memory ? "on" : "off"}</dd>
        <dt>Tokens</dt>
        <dd>
          {u.input + (u.cache_read ?? 0)} in · {u.output} out
          {u.cost_usd_estimate !== undefined ? ` · ~$${u.cost_usd_estimate.toFixed(4)} (estimate)` : ""}
        </dd>
      </dl>
      {a.prompt && (
        <details>
          <summary>Prompt</summary>
          <pre className="code">{a.prompt}</pre>
        </details>
      )}
    </>
  );
}
