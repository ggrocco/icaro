import { useState } from "react";
import { ErrorBox, Loading, PageHeader, When } from "../components/common";
import { Icon } from "../components/icons";
import { useUpdateStatus } from "../components/UpdateBanner";
import { DAEMON_LOG, installAction, outcomeText, policyText, updateApi, waitingText, type UpdateStatus } from "../update";

// Settings shows the daemon's settings that the UI has something to say
// about. They are set in ~/.icaro/config.yaml; this page only reads them.
export function Settings() {
  return (
    <section aria-labelledby="settings-title">
      <PageHeader
        id="settings-title"
        title="Settings"
        subtitle={
          <>
            Set in <code>~/.icaro/config/icaro.yaml</code> (<code>icaro config show</code> prints them); the daemon reads them when it starts.
          </>
        }
      />
      <Updates />
    </section>
  );
}

function Updates() {
  const { status, setStatus } = useUpdateStatus();
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  const act = (f: () => Promise<UpdateStatus>) => async () => {
    setBusy(true);
    setErr(undefined);
    try {
      setStatus(await f());
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="card settings-section" aria-labelledby="updates-title">
      <header className="settings-head">
        <h2 id="updates-title">Updates</h2>
        {status && (
          <button disabled={busy || !status.policy.checks} onClick={act(updateApi.check)}>
            <Icon name="refresh" />
            Check now
          </button>
        )}
      </header>
      {!status && <Loading what="update status" />}
      {status && <UpdateFacts s={status} busy={busy} act={act} />}
      {err && <ErrorBox error={err} />}
      <p className="hint">
        <code>update.auto</code>, <code>update.channel</code>, <code>update.window</code> and <code>update.max_defer</code> set the policy; see
        Upgrading in the docs.
      </p>
    </section>
  );
}

function UpdateFacts({ s, busy, act }: { s: UpdateStatus; busy: boolean; act: (f: () => Promise<UpdateStatus>) => () => void }) {
  const action = installAction(s);
  return (
    <dl className="kv">
      <dt>Version</dt>
      <dd>
        {s.current}
        {s.available && s.latest && (
          <>
            {" "}
            · {s.latest} available
            {s.notes_url && (
              <>
                {" "}
                (
                <a href={s.notes_url} target="_blank" rel="noreferrer">
                  release notes
                </a>
                )
              </>
            )}
            {action.type === "install" && !s.pending && (
              <button className="ghost" disabled={busy} onClick={act(updateApi.install)}>
                Install now
              </button>
            )}
          </>
        )}
      </dd>
      <dt>Policy</dt>
      <dd>
        {policyText[s.policy.auto]}
        {s.policy.window && <span className="muted"> · window {s.policy.window}</span>}
      </dd>
      <dt>Channel</dt>
      <dd>{s.policy.channel}</dd>
      <dt>Installed with</dt>
      <dd>
        {s.install.mode === "self" && "this binary replaces itself"}
        {s.install.mode === "package_manager" && (
          <>
            a package manager: <code>{s.install.command}</code>
          </>
        )}
        {s.install.mode === "unsupported" && <>cannot update itself: {s.install.reason}</>}
      </dd>
      <dt>Last check</dt>
      <dd>
        {!s.policy.checks ? (
          <span className="muted">off (update.check: false)</span>
        ) : (
          <>
            <When ts={s.checked_at} />
            {s.last_error && <span className="error-text"> · failed: {s.last_error}</span>}
            {s.last_success && s.last_success !== s.checked_at && (
              <span className="muted">
                {" "}
                · last success <When ts={s.last_success} />
              </span>
            )}
          </>
        )}
      </dd>
      {s.pending && (
        <>
          <dt>Pending install</dt>
          <dd>
            {s.pending}, {waitingText(s.waiting)}
            {s.pending_since && (
              <span className="muted">
                {" "}
                · staged <When ts={s.pending_since} />
              </span>
            )}
            <button className="ghost" disabled={busy} onClick={act(updateApi.install)}>
              Install now
            </button>
          </dd>
        </>
      )}
      {s.skipped && (
        <>
          <dt>Skipped</dt>
          <dd>
            {s.skipped}
            <button className="ghost" disabled={busy} onClick={act(() => updateApi.skip(""))}>
              Offer it again
            </button>
          </dd>
        </>
      )}
      {s.last_install && (
        <>
          <dt>Last install</dt>
          <dd>
            {outcomeText(s.last_install)} <When ts={s.last_install.at} />
            {s.last_install.outcome === "rolled_back" && (
              <span className="muted">
                {" "}
                · startup log: <code>{DAEMON_LOG}</code>
              </span>
            )}
          </dd>
        </>
      )}
    </dl>
  );
}
