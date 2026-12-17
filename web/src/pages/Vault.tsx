import { useState } from "react";
import { api, type VaultAuditQuery } from "../api";
import { Empty, ErrorBox, Loading, PageHeader, When, useLoad } from "../components/common";
import { Icon } from "../components/icons";
import { href } from "../router";

// Vault lists the entries agents may read (ADR 0049) and the audit of
// every access. Values never reach the UI: entries and grants change with
// `icaro vault`, and only granted sessions read values, through vault_get.
export function Vault() {
  const entries = useLoad(api.vault, []);
  return (
    <section aria-labelledby="vault-title">
      <PageHeader
        id="vault-title"
        title="Vault"
        subtitle="Logins and tokens agents may use. Values are never shown here; a granted session reads them with vault_get, and every access is audited."
      >
        <button onClick={entries.reload}>
          <Icon name="refresh" />
          Refresh
        </button>
      </PageHeader>
      {entries.loading && !entries.data && <Loading what="vault" />}
      {entries.error && <ErrorBox error={entries.error} retry={entries.reload} />}
      {entries.data && entries.data.length === 0 && (
        <Empty title="No vault entries" icon="vault">
          Add one with <code>icaro vault set NAME --kind login --url https://… --field username=…</code>, then grant it to a profile with{" "}
          <code>icaro vault grant NAME --profile P</code>.
        </Empty>
      )}
      {entries.data && entries.data.length > 0 && (
        <div className="scroll-x">
          <table>
            <thead>
              <tr>
                <th scope="col">Entry</th>
                <th scope="col">Kind</th>
                <th scope="col">Fields</th>
                <th scope="col">Granted to</th>
                <th scope="col">Updated</th>
              </tr>
            </thead>
            <tbody>
              {entries.data.map((e) => (
                <tr key={e.name}>
                  <td>
                    <strong>{e.name}</strong>
                    {e.url && <div className="muted small">{e.url}</div>}
                  </td>
                  <td>{e.kind}</td>
                  <td className="muted">{e.fields.join(", ")}</td>
                  <td>
                    {(e.grants ?? []).length === 0 ? (
                      <span className="muted">no one (not readable)</span>
                    ) : (
                      (e.grants ?? []).map((g) => (
                        <span key={g.profile + g.project} className="tag" title={g.project || "every project"}>
                          {g.profile}
                          {g.project ? ` · ${g.project.split("/").pop()}` : ""}
                        </span>
                      ))
                    )}
                  </td>
                  <td className="muted">
                    <When ts={e.updated_at} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <Audit />
    </section>
  );
}

const actions = ["", "get", "denied", "list", "set", "delete", "grant", "revoke", "desktop_open", "desktop_close", "desktop_control", "desktop_control_end"];

function Audit() {
  const [q, setQ] = useState<VaultAuditQuery>({});
  const audit = useLoad(() => api.vaultAudit({ ...q, limit: 200 }), [q.entry, q.session, q.action]);
  const set = (k: keyof VaultAuditQuery) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setQ({ ...q, [k]: e.target.value });
  return (
    <section aria-labelledby="audit-title" className="card">
      <h2 id="audit-title">Audit</h2>
      <p className="muted small">
        Every read, refusal and change, newest first, including who opened a session's desktop. Rows are written before a value is returned.
      </p>
      <div className="row">
        <label className="field">
          <span className="label">Entry</span>
          <input value={q.entry ?? ""} onChange={set("entry")} placeholder="any" />
        </label>
        <label className="field">
          <span className="label">Session</span>
          <input value={q.session ?? ""} onChange={set("session")} placeholder="any" />
        </label>
        <label className="field">
          <span className="label">Action</span>
          <select value={q.action ?? ""} onChange={set("action")}>
            {actions.map((a) => (
              <option key={a} value={a}>
                {a || "any"}
              </option>
            ))}
          </select>
        </label>
      </div>
      {audit.loading && !audit.data && <Loading what="audit" />}
      {audit.error && <ErrorBox error={audit.error} retry={audit.reload} />}
      {audit.data && audit.data.length === 0 && <p className="muted">No matching rows.</p>}
      {audit.data && audit.data.length > 0 && (
        <div className="scroll-x">
          <table>
            <thead>
              <tr>
                <th scope="col">When</th>
                <th scope="col">Action</th>
                <th scope="col">Entry</th>
                <th scope="col">Who</th>
                <th scope="col">Session</th>
                <th scope="col">Outcome</th>
              </tr>
            </thead>
            <tbody>
              {audit.data.map((r) => (
                <tr key={r.id}>
                  <td className="muted">
                    <When ts={r.at} />
                  </td>
                  <td>{r.action}</td>
                  <td>
                    {r.entry || <span className="muted">—</span>}
                    {r.field && <span className="muted"> · {r.field}</span>}
                  </td>
                  <td>{r.principal || <span className="muted">—</span>}</td>
                  <td>
                    {r.session_id ? (
                      <>
                        {r.session_id}
                        {r.profile && <span className="muted"> · {r.profile}</span>}
                        {r.action.startsWith("desktop") && (
                          <>
                            {" "}
                            <a href={href("sessions", r.session_id, "desktop")}>open</a>
                          </>
                        )}
                      </>
                    ) : (
                      <span className="muted">—</span>
                    )}
                  </td>
                  <td>
                    <span className={"tag" + (r.outcome === "ok" ? "" : " warn")}>{r.outcome}</span>
                    {r.reason && <div className="muted small">{r.reason}</div>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
