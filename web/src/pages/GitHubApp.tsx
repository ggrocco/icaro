import { useEffect, useRef, useState } from "react";
import { api, type GitHubAppFlow } from "../api";
import { ErrorBox, Loading, useLoad } from "../components/common";
import { appMode, installationState, waitFlow, webLink } from "../githubapp";

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

// GitHubAppPanel sets up the GitHub App an integration authenticates as
// (ADR 0041): GitHub's App Manifest flow, or an App made by hand; and
// shows the auth in use, the App and its installations.
export function GitHubAppPanel({ name }: { name: string }) {
  const st = useLoad(() => api.githubAppStatus(name), [name]);
  const [org, setOrg] = useState("");
  const [appName, setAppName] = useState("");
  const [appID, setAppID] = useState("");
  const [pem, setPem] = useState("");
  const [flow, setFlow] = useState<GitHubAppFlow | undefined>();
  const [msg, setMsg] = useState<string | undefined>();
  const [err, setErr] = useState<Error | undefined>();
  const [busy, setBusy] = useState(false);
  const gone = useRef(false);
  useEffect(() => {
    gone.current = false;
    return () => {
      gone.current = true;
    };
  }, []);

  const create = async () => {
    setErr(undefined);
    setMsg(undefined);
    setBusy(true);
    try {
      const f = await api.beginGitHubApp(name, org.trim(), appName.trim());
      setFlow(f);
      const done = await waitFlow(f.id, api.githubAppFlow, sleep, () => gone.current);
      if (!done) return;
      setFlow(undefined);
      setMsg(
        `GitHub App ${done.app?.slug || done.app?.app_id || ""} is set up.` +
          (done.webhook_active ? "" : " Its webhook is inactive, since the daemon has no daemon.public_url: actions work, triggers do not."),
      );
      st.reload();
    } catch (e) {
      setFlow(undefined);
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  const useExisting = async (e: React.FormEvent) => {
    e.preventDefault();
    setErr(undefined);
    setMsg(undefined);
    setBusy(true);
    try {
      const app = await api.useGitHubApp(name, appID.trim(), pem);
      setPem("");
      setMsg(`GitHub App ${app.slug || app.app_id} is set up.`);
      st.reload();
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };

  const s = st.data;
  const install = webLink(s?.app?.install_url);
  const page = webLink(s?.app?.html_url);
  const installs = s?.installations ?? [];
  const start = webLink(flow?.start_url);
  return (
    <section className="card" aria-labelledby="gh-app-title">
      <h2 id="gh-app-title">GitHub App</h2>
      {st.loading && !s && <Loading what="GitHub App" />}
      {st.error && <ErrorBox error={st.error} retry={st.reload} />}
      {s && (
        <>
          <p>
            {appMode(s)}
            {page && (
              <>
                {" · "}
                <a href={page} target="_blank" rel="noopener noreferrer">
                  settings
                </a>
              </>
            )}
            {install && (
              <>
                {" · "}
                <a href={install} target="_blank" rel="noopener noreferrer">
                  install on repositories
                </a>
              </>
            )}
          </p>
          {s.last_token_error && (
            <div className="notice" role="status">
              Last token error ({new Date(s.last_token_error.at).toLocaleString()}): {s.last_token_error.error}
            </div>
          )}
          {installs.length === 0 ? (
            <p className="muted small">No installations recorded.</p>
          ) : (
            <div className="scroll-x">
              <table>
                <thead>
                  <tr>
                    <th scope="col">Installation</th>
                    <th scope="col">Account</th>
                    <th scope="col">Type</th>
                    <th scope="col">Repositories</th>
                    <th scope="col">State</th>
                  </tr>
                </thead>
                <tbody>
                  {installs.map((i) => (
                    <tr key={i.id}>
                      <td>{i.id}</td>
                      <td>{i.account || "—"}</td>
                      <td>{i.target_type || "—"}</td>
                      <td>{i.repository_selection || "—"}</td>
                      <td>
                        <span className="tag">{installationState(i)}</span>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
      )}
      {msg && (
        <div className="notice" role="status">
          {msg}
        </div>
      )}
      {err && <ErrorBox error={err} />}
      <h3>Create a GitHub App</h3>
      <p className="muted small">
        GitHub's App Manifest flow: Ícaro fills in the permissions and events this integration needs; you confirm the App on GitHub, and the daemon
        stores its id, private key and webhook secret. The link is valid for ten minutes.
      </p>
      <div className="row">
        <label className="field">
          <span className="label">Organisation</span>
          <input value={org} onChange={(e) => setOrg(e.target.value)} placeholder="your account" />
        </label>
        <label className="field">
          <span className="label">App name</span>
          <input value={appName} onChange={(e) => setAppName(e.target.value)} placeholder="icaro-…" maxLength={34} />
        </label>
      </div>
      {start ? (
        <p role="status">
          <a className="button primary" href={start} target="_blank" rel="noopener noreferrer">
            Continue on GitHub
          </a>{" "}
          <span className="muted small">Waiting for GitHub to redirect back…</span>
        </p>
      ) : (
        <button className="primary" onClick={create} disabled={busy}>
          Create GitHub App
        </button>
      )}
      <form onSubmit={useExisting}>
        <h3>Use an existing App</h3>
        <label className="field">
          <span className="label">App id</span>
          <input value={appID} onChange={(e) => setAppID(e.target.value)} inputMode="numeric" pattern="[0-9]+" required />
        </label>
        <label className="field">
          <span className="label">Private key</span>
          <textarea value={pem} onChange={(e) => setPem(e.target.value)} rows={4} placeholder="-----BEGIN RSA PRIVATE KEY-----" spellCheck={false} required />
          <span className="hint">The .pem GitHub downloads; the daemon checks it with GitHub before storing it.</span>
        </label>
        <button type="submit" disabled={busy || !appID || !pem}>
          Check & store
        </button>
      </form>
    </section>
  );
}
