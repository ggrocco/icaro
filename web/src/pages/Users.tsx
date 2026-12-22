import { useState } from "react";
import { accounts, type AccountUser, type Provider, type UserCreated } from "../accounts";
import { ErrorBox, Loading, PageHeader, When, useLoad } from "../components/common";
import { Icon } from "../components/icons";

const SCOPES = ["read", "write", "admin"];

// Users is the admin's list of accounts (ADR 0062). Adding or resetting a
// user returns an enrollment link, valid for 24 hours, to hand to that
// person; it is shown here once.
export function Users() {
  const users = useLoad(accounts.users, []);
  const info = useLoad(accounts.info, []);
  const providers = info.data?.providers ?? [];
  const [err, setErr] = useState<Error | undefined>();
  const [link, setLink] = useState<UserCreated | undefined>();
  const act = async (f: () => Promise<unknown>) => {
    setErr(undefined);
    try {
      await f();
      users.reload();
    } catch (e) {
      setErr(e as Error);
    }
  };
  const status = (u: AccountUser) => {
    if (u.locked_until && new Date(u.locked_until) > new Date()) return "locked";
    return u.status;
  };
  return (
    <section aria-labelledby="users-title">
      <PageHeader id="users-title" title="Users" subtitle="People who sign in to this daemon with a passkey, or a one-time code and an authenticator app.">
        <button onClick={users.reload}>
          <Icon name="refresh" />
          Refresh
        </button>
      </PageHeader>
      {users.loading && !users.data && <Loading what="users" />}
      {users.error && <ErrorBox error={users.error} retry={users.reload} />}
      {err && <ErrorBox error={err} />}
      {link && <EnrollLink created={link} onClose={() => setLink(undefined)} />}
      {users.data && (
        <div className="scroll-x">
          <table>
            <thead>
              <tr>
                <th scope="col">User</th>
                <th scope="col">Scope</th>
                <th scope="col">Status</th>
                <th scope="col">Factors</th>
                {providers.length > 0 && <th scope="col">Identity providers</th>}
                <th scope="col">Last sign-in</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {users.data.map((u) => (
                <tr key={u.name}>
                  <td>
                    {u.name} {u.display_name && <span className="muted">· {u.display_name}</span>}
                  </td>
                  <td>
                    <select
                      aria-label={`Scope of ${u.name}`}
                      value={u.scope}
                      onChange={(e) => act(() => accounts.updateUser(u.name, { scope: e.target.value }))}
                    >
                      {SCOPES.map((s) => (
                        <option key={s}>{s}</option>
                      ))}
                    </select>
                  </td>
                  <td>
                    <span className={"tag" + (status(u) === "active" ? "" : " warn")}>{status(u)}</span>
                  </td>
                  <td className="muted small">
                    {u.passkeys} passkey{u.passkeys === 1 ? "" : "s"}
                    {u.totp ? " · authenticator" : ""} · {u.recovery_codes} recovery
                  </td>
                  {providers.length > 0 && (
                    <td className="small">
                      {(u.identities ?? []).map((i) => (
                        <div key={i.provider}>
                          {i.provider}: {i.email}
                          {!i.bound && <span className="muted"> (not used yet)</span>}{" "}
                          <button
                            className="ghost"
                            aria-label={`Unlink ${u.name} from ${i.provider}`}
                            onClick={() =>
                              window.confirm(`Unlink ${u.name} from ${i.provider}? Their sessions from it end.`) &&
                              act(() => accounts.unlinkIdentity(u.name, i.provider))
                            }
                          >
                            <Icon name="trash" />
                          </button>
                        </div>
                      ))}
                      {!u.identities?.length && <span className="muted">none</span>}
                    </td>
                  )}
                  <td className="muted">{u.last_login_at ? <When ts={u.last_login_at} /> : "never"}</td>
                  <td className="actions">
                    {u.status === "disabled" ? (
                      <button className="ghost" onClick={() => act(() => accounts.enableUser(u.name))}>
                        Enable
                      </button>
                    ) : (
                      <button className="ghost" onClick={() => act(() => accounts.disableUser(u.name))}>
                        Disable
                      </button>
                    )}
                    <button
                      className="ghost"
                      onClick={() =>
                        window.confirm(`Reset ${u.name}? Their passkeys, authenticator and recovery codes are removed and they get a new enrollment link.`) &&
                        act(async () => setLink(await accounts.resetUser(u.name)))
                      }
                    >
                      Reset
                    </button>
                    <button
                      className="ghost"
                      aria-label={`Remove ${u.name}`}
                      onClick={() => window.confirm(`Remove ${u.name}? This cannot be undone.`) && act(() => accounts.deleteUser(u.name))}
                    >
                      <Icon name="trash" />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <AddUser
        onCreated={(c) => {
          setLink(c);
          users.reload();
        }}
      />
      {providers.length > 0 && users.data && users.data.length > 0 && (
        <LinkIdentity users={users.data} providers={providers} onLinked={users.reload} />
      )}
    </section>
  );
}

function EnrollLink({ created, onClose }: { created: UserCreated; onClose: () => void }) {
  const hours = Math.round(created.expires_in_seconds / 3600);
  return (
    <div className="card" role="status">
      <p>
        Send this enrollment link to <strong>{created.user.name}</strong>. It works once, for {hours} hours, and is not shown again:
      </p>
      <p>
        <code className="secret">{created.enroll_url}</code>
      </p>
      <button onClick={() => navigator.clipboard?.writeText(created.enroll_url)}>Copy link</button>{" "}
      <button className="ghost" onClick={onClose}>
        Done
      </button>
    </div>
  );
}

function AddUser({ onCreated }: { onCreated: (c: UserCreated) => void }) {
  const empty = { name: "", display_name: "", scope: "write" };
  const [form, setForm] = useState(empty);
  const [err, setErr] = useState<Error | undefined>();
  const [busy, setBusy] = useState(false);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setErr(undefined);
    setBusy(true);
    try {
      onCreated(await accounts.createUser({ ...form, name: form.name.trim(), display_name: form.display_name.trim() }));
      setForm(empty);
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="card form" onSubmit={submit} aria-labelledby="add-user-title">
      <h2 id="add-user-title">Add a user</h2>
      <div className="row">
        <label className="field">
          <span className="label">Name</span>
          <input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="name" pattern="[a-z][a-z0-9._-]{0,63}" required />
        </label>
        <label className="field">
          <span className="label">Display name</span>
          <input value={form.display_name} onChange={(e) => setForm({ ...form, display_name: e.target.value })} placeholder="Full name" maxLength={100} />
        </label>
        <label className="field">
          <span className="label">Scope</span>
          <select value={form.scope} onChange={(e) => setForm({ ...form, scope: e.target.value })}>
            {SCOPES.map((s) => (
              <option key={s}>{s}</option>
            ))}
          </select>
        </label>
      </div>
      <button className="primary" type="submit" disabled={busy || !form.name}>
        Add user
      </button>
      {err && <ErrorBox error={err} />}
    </form>
  );
}

// LinkIdentity lets a user sign in at an OpenID provider (ADR 0064): the
// first sign-in there whose verified email matches binds that identity.
function LinkIdentity({ users, providers, onLinked }: { users: AccountUser[]; providers: Provider[]; onLinked: () => void }) {
  const [form, setForm] = useState({
    name: users[0].name,
    provider: providers[0].name,
    email: "",
  });
  const [err, setErr] = useState<Error | undefined>();
  const [busy, setBusy] = useState(false);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setErr(undefined);
    setBusy(true);
    try {
      await accounts.linkIdentity(form.name, form.provider, form.email.trim());
      setForm({ ...form, email: "" });
      onLinked();
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="card form" onSubmit={submit} aria-labelledby="link-identity-title">
      <h2 id="link-identity-title">Link an identity provider</h2>
      <p className="muted small">
        The user can then also sign in at the provider. Their account must be enrolled; a sign-in the provider reports without a second factor also
        asks for their passkey.
      </p>
      <div className="row">
        <label className="field">
          <span className="label">User</span>
          <select value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })}>
            {users.map((u) => (
              <option key={u.name}>{u.name}</option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="label">Provider</span>
          <select value={form.provider} onChange={(e) => setForm({ ...form, provider: e.target.value })}>
            {providers.map((p) => (
              <option key={p.name} value={p.name}>
                {p.label}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="label">Email at the provider</span>
          <input
            type="email"
            value={form.email}
            onChange={(e) => setForm({ ...form, email: e.target.value })}
            placeholder="name@example.com"
            required
          />
        </label>
      </div>
      <button className="primary" type="submit" disabled={busy || !form.email}>
        Link
      </button>
      {err && <ErrorBox error={err} />}
    </form>
  );
}
