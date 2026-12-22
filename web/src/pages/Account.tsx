import { useState } from "react";
import { ApiError, api } from "../api";
import { accounts, createPasskey, methodLabel, passkeysSupported } from "../accounts";
import { ErrorBox, Loading, PageHeader, When, useLoad } from "../components/common";
import { Icon } from "../components/icons";
import { RecoveryCodes } from "./SignIn";

// Account is the signed-in user's own page (ADR 0062): their passkeys,
// authenticator app and recovery codes. Changing a factor needs a sign-in
// within the last ten minutes; past that, the daemon answers 403 and the
// page offers to sign in again.
export function Account() {
  const acct = useLoad(accounts.account, []);
  const [err, setErr] = useState<Error | undefined>();
  const [codes, setCodes] = useState<string[] | undefined>();
  const [totp, setTotp] = useState<{ flow: string; secret: string; uri: string; code: string } | undefined>();
  const act = async (f: () => Promise<unknown>) => {
    setErr(undefined);
    try {
      await f();
      acct.reload();
    } catch (e) {
      setErr(e as Error);
    }
  };
  const addPasskey = () =>
    act(async () => {
      const name = window.prompt("Name this passkey (so you can tell it apart):", "") ?? "";
      const { flow, options } = await accounts.addPasskeyBegin();
      await accounts.addPasskeyFinish(flow, name.trim(), await createPasskey(options));
    });
  const stale = err instanceof ApiError && err.status === 403;
  const a = acct.data;
  return (
    <section aria-labelledby="account-title">
      <PageHeader id="account-title" title="Account" subtitle="How you sign in: passkeys first, your authenticator app and recovery codes as the fallback." />
      {acct.loading && !a && <Loading what="account" />}
      {acct.error && <ErrorBox error={acct.error} retry={acct.reload} />}
      {err && (
        <div>
          <ErrorBox error={err} />
          {stale && (
            <p>
              <button onClick={() => api.logout().then(() => window.location.reload())}>Sign in again</button>
            </p>
          )}
        </div>
      )}
      {a && (
        <>
          <dl className="card facts">
            <dt>User</dt>
            <dd>
              {a.display_name ? `${a.display_name} (${a.name})` : a.name} · {a.scope}
            </dd>
            <dt>This session</dt>
            <dd>
              {methodLabel(a.method)}, <When ts={a.signed_in_at} />
            </dd>
            {!!a.identities?.length && (
              <>
                <dt>Identity providers</dt>
                <dd>
                  <ul className="identity-list">
                    {a.identities.map((i) => (
                      <li key={i.provider}>
                        {i.provider}: {i.email}
                        {i.last_used_at ? (
                          <span className="muted">
                            {" "}
                            · last used <When ts={i.last_used_at} />
                          </span>
                        ) : (
                          <span className="muted"> · not used yet</span>
                        )}
                      </li>
                    ))}
                  </ul>
                </dd>
              </>
            )}
          </dl>
          {!a.recent && <p className="muted small">To change how you sign in, sign out and sign in again first: changes need a sign-in in the last ten minutes.</p>}

          <h2>Passkeys</h2>
          <div className="scroll-x">
            <table>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Added</th>
                  <th scope="col">Last used</th>
                  <th scope="col">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {a.passkey_list.map((p) => (
                  <tr key={p.id}>
                    <td>
                      {p.name || <span className="muted">unnamed</span>} {p.synced && <span className="tag">synced</span>}
                    </td>
                    <td className="muted">
                      <When ts={p.created_at} />
                    </td>
                    <td className="muted">{p.last_used_at ? <When ts={p.last_used_at} /> : "never"}</td>
                    <td>
                      <button
                        className="ghost"
                        disabled={a.passkey_list.length < 2}
                        title={a.passkey_list.length < 2 ? "Your only passkey cannot be removed" : undefined}
                        onClick={() => window.confirm(`Remove the passkey ${p.name || p.id}?`) && act(() => accounts.removePasskey(p.id))}
                      >
                        <Icon name="trash" />
                        Remove
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {passkeysSupported() && (
            <button onClick={addPasskey}>
              <Icon name="plus" />
              Add a passkey
            </button>
          )}

          <h2>Authenticator app</h2>
          {!totp && (
            <button
              onClick={() =>
                act(async () => {
                  const t = await accounts.totpBegin();
                  setTotp({ ...t, code: "" });
                })
              }
            >
              Replace authenticator
            </button>
          )}
          {totp && (
            <form
              className="card form"
              onSubmit={(e) => {
                e.preventDefault();
                void act(async () => {
                  await accounts.totpFinish(totp.flow, totp.code.trim());
                  setTotp(undefined);
                });
              }}
            >
              <p className="muted small">Add this setup key to your authenticator app; the old one stops working once you confirm.</p>
              <p>
                <code className="secret">{totp.secret.replace(/(.{4})/g, "$1 ").trim()}</code> · <a href={totp.uri}>Open in an authenticator app</a>
              </p>
              <label className="field">
                <span className="label">Code from the app</span>
                <input
                  value={totp.code}
                  onChange={(e) => setTotp({ ...totp, code: e.target.value })}
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  required
                />
              </label>
              <button className="primary" type="submit" disabled={!totp.code}>
                Confirm
              </button>
              <button type="button" className="ghost" onClick={() => setTotp(undefined)}>
                Cancel
              </button>
            </form>
          )}

          <h2>Recovery codes</h2>
          <p className="muted small">{a.recovery_codes} unused.</p>
          {codes && <RecoveryCodes codes={codes} />}
          <button
            onClick={() =>
              window.confirm("Replace your recovery codes? The current ones stop working.") &&
              act(async () => setCodes(await accounts.regenerateRecovery()))
            }
          >
            New recovery codes
          </button>
        </>
      )}
    </section>
  );
}
