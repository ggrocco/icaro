import { useEffect, useState } from "react";
import { accounts, createPasskey, getPasskey, oidcStartURL, passkeysSupported, type Provider, type SignedIn } from "../accounts";
import { ErrorBox, Loading } from "../components/common";
import { Logo } from "../components/icons";

// AccountsSignIn is the sign-in page under auth.mode accounts (ADR 0062):
// a passkey first, or a one-time code (from `icaro ui --user`, or a
// recovery code) together with the authenticator app's code. With
// auth.oidc, an OpenID provider such as Okta too (ADR 0063).
export function AccountsSignIn({
  code: linkCode,
  providers = [],
  failed,
  onSignedIn,
}: {
  code: string;
  providers?: Provider[];
  failed?: "failed" | "unavailable";
  onSignedIn: () => void;
}) {
  const [err, setErr] = useState<Error | undefined>();
  const [busy, setBusy] = useState(false);
  const [fallback, setFallback] = useState(!!linkCode || !passkeysSupported());
  const [form, setForm] = useState({ name: "", code: linkCode, totp: "" });
  const [codes, setCodes] = useState<string[] | undefined>();
  const done = (s: SignedIn) => {
    window.history.replaceState(null, "", window.location.pathname + "#/");
    // A recovery-code sign-in spends a code; the answer says nothing new
    // unless the daemon issued replacements.
    if (s.recovery_codes?.length) setCodes(s.recovery_codes);
    else onSignedIn();
  };
  const passkey = async () => {
    setErr(undefined);
    setBusy(true);
    try {
      const { flow, options } = await accounts.passkeyBegin();
      done(await accounts.passkeyFinish(flow, await getPasskey(options)));
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setErr(undefined);
    setBusy(true);
    try {
      done(await accounts.fallback(form.name.trim(), form.code.trim(), form.totp.trim()));
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  const set = (k: keyof typeof form) => (e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, [k]: e.target.value });
  if (codes) return <RecoveryCodesCard codes={codes} onDone={onSignedIn} />;
  return (
    <main className="login" id="main">
      <div className="login-card">
        <Logo />
        <h1>Sign in to Ícaro</h1>
        <p className="subtitle">Use the passkey on this device, or a one-time code with your authenticator app.</p>
        {failed && (
          <p className="warn" role="alert">
            {failed === "unavailable"
              ? "The identity provider could not be reached. Try again, or sign in with a passkey."
              : "That sign-in did not work. Your administrator may not have linked your account to the provider yet."}
          </p>
        )}
        {passkeysSupported() && (
          <button className="primary" onClick={passkey} disabled={busy}>
            Sign in with a passkey
          </button>
        )}
        {providers.map((p) => (
          <a key={p.name} className="button provider" href={oidcStartURL(p.name)}>
            Sign in with {p.label}
          </a>
        ))}
        {!fallback && (
          <button className="ghost" onClick={() => setFallback(true)}>
            Use a one-time code instead
          </button>
        )}
        {fallback && (
          <form onSubmit={submit} aria-label="Sign in with a one-time code">
            <label className="field">
              <span className="label">User name</span>
              <input value={form.name} onChange={set("name")} autoComplete="username" autoFocus required />
            </label>
            <label className="field">
              <span className="label">One-time code</span>
              <input value={form.code} onChange={set("code")} type="password" autoComplete="off" placeholder="icu_… or a recovery code" required />
              <span className="hint">
                On the machine running Ícaro, <code>icaro ui --user NAME</code> prints a sign-in link with a code valid for two minutes. A
                recovery code works too, once.
              </span>
            </label>
            <label className="field">
              <span className="label">Authenticator code</span>
              <input
                value={form.totp}
                onChange={set("totp")}
                inputMode="numeric"
                autoComplete="one-time-code"
                pattern="[0-9 ]{6,7}"
                placeholder="123456"
                required
              />
            </label>
            <button className={passkeysSupported() ? "" : "primary"} type="submit" disabled={busy || !form.name || !form.code || !form.totp}>
              Sign in
            </button>
          </form>
        )}
        {err && <ErrorBox error={err} />}
      </div>
    </main>
  );
}

// Enroll sets up a new (or reset) account from its enrollment link: a
// passkey on this device, then the authenticator app, then the recovery
// codes, shown once.
export function Enroll({ code, onSignedIn }: { code: string; onSignedIn: () => void }) {
  const [start, setStart] = useState<Awaited<ReturnType<typeof accounts.enrollBegin>> | undefined>();
  const [err, setErr] = useState<Error | undefined>();
  const [busy, setBusy] = useState(false);
  const [form, setForm] = useState({ passkey: "", totp: "" });
  const [codes, setCodes] = useState<string[] | undefined>();
  useEffect(() => {
    accounts.enrollBegin(code).then(setStart, setErr);
  }, [code]);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!start) return;
    setErr(undefined);
    setBusy(true);
    try {
      // The passkey ceremony runs first; the daemon checks it and the
      // authenticator code together, so a half-done enrollment saves
      // nothing.
      const credential = await createPasskey(start.options);
      const s = await accounts.enrollFinish({ code, flow: start.flow, credential, passkey_name: form.passkey.trim(), totp: form.totp.trim() });
      window.history.replaceState(null, "", window.location.pathname + "#/");
      setCodes(s.recovery_codes ?? []);
    } catch (e) {
      setErr(e as Error);
      // A flow is single use: start a fresh one for the next attempt.
      accounts.enrollBegin(code).then(setStart, () => undefined);
    } finally {
      setBusy(false);
    }
  };
  if (codes) return <RecoveryCodesCard codes={codes} onDone={onSignedIn} />;
  return (
    <main className="login" id="main">
      <div className="login-card wide">
        <Logo />
        <h1>Set up your account</h1>
        {!start && !err && <Loading what="enrollment" />}
        {start && (
          <form onSubmit={submit} aria-label="Set up your account">
            <p className="subtitle">
              Signing in as <strong>{start.display_name || start.name}</strong> takes a passkey on this device, with your authenticator app as
              the fallback.
            </p>
            {!passkeysSupported() && <p className="warn">This browser cannot create passkeys. Open this link in a current browser.</p>}
            <label className="field">
              <span className="label">Passkey name</span>
              <input value={form.passkey} onChange={(e) => setForm({ ...form, passkey: e.target.value })} placeholder="Laptop" maxLength={64} />
              <span className="hint">So you can tell your passkeys apart later. You can add more from your account page.</span>
            </label>
            <fieldset>
              <legend>Authenticator app</legend>
              <p className="muted small">
                Add this account to an authenticator app (1Password, Google Authenticator, Aegis…) with the setup key, or open the link on the
                device that has the app.
              </p>
              <p>
                <code className="secret" aria-label="Setup key">
                  {start.totp_secret.replace(/(.{4})/g, "$1 ").trim()}
                </code>
              </p>
              <p>
                <a href={start.totp_uri}>Open in an authenticator app</a>
              </p>
              <label className="field">
                <span className="label">Code from the app</span>
                <input
                  value={form.totp}
                  onChange={(e) => setForm({ ...form, totp: e.target.value })}
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  pattern="[0-9 ]{6,7}"
                  placeholder="123456"
                  required
                />
              </label>
            </fieldset>
            <button className="primary" type="submit" disabled={busy || !form.totp || !passkeysSupported()}>
              Create passkey and finish
            </button>
          </form>
        )}
        {err && <ErrorBox error={err} />}
      </div>
    </main>
  );
}

// StepUp finishes a provider sign-in the provider reported without
// multi-factor authentication: the account's own passkey confirms it.
export function StepUp({ token, onSignedIn }: { token: string; onSignedIn: () => void }) {
  const [err, setErr] = useState<Error | undefined>();
  const [busy, setBusy] = useState(false);
  const [start, setStart] = useState<Awaited<ReturnType<typeof accounts.stepUpBegin>> | undefined>();
  useEffect(() => {
    // The token is single use: the URL no longer needs it.
    window.history.replaceState(null, "", window.location.pathname + "#/oidc/stepup");
    accounts.stepUpBegin(token).then(setStart, setErr);
  }, [token]);
  const confirm = async () => {
    if (!start) return;
    setErr(undefined);
    setBusy(true);
    try {
      await accounts.stepUpFinish(start.flow, await getPasskey(start.options));
      onSignedIn();
    } catch (e) {
      setErr(e as Error);
      setStart(undefined); // the flow is spent: sign in again
    } finally {
      setBusy(false);
    }
  };
  return (
    <main className="login" id="main">
      <div className="login-card">
        <Logo />
        <h1>Confirm with your passkey</h1>
        <p className="subtitle">Your identity provider signed you in without a second factor. Use your Ícaro passkey to finish.</p>
        {start && (
          <button className="primary" onClick={confirm} disabled={busy || !passkeysSupported()}>
            Use my passkey
          </button>
        )}
        {err && <ErrorBox error={err} />}
        {(err || !passkeysSupported()) && (
          <a className="button ghost" href="#/">
            Back to sign-in
          </a>
        )}
      </div>
    </main>
  );
}

// RecoveryCodesCard shows new recovery codes once.
export function RecoveryCodesCard({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  return (
    <main className="login" id="main">
      <div className="login-card">
        <Logo />
        <h1>Save your recovery codes</h1>
        <RecoveryCodes codes={codes} />
        <button className="primary" onClick={onDone}>
          I saved them
        </button>
      </div>
    </main>
  );
}

export function RecoveryCodes({ codes }: { codes: string[] }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="recovery-codes">
      <p className="muted small">
        Each code signs you in once, together with your authenticator app, if you lose your passkeys. They are not shown again; store them in a
        password manager.
      </p>
      <ol>
        {codes.map((c) => (
          <li key={c}>
            <code>{c}</code>
          </li>
        ))}
      </ol>
      <button
        className="ghost"
        onClick={() =>
          navigator.clipboard?.writeText(codes.join("\n")).then(
            () => setCopied(true),
            () => setCopied(false),
          )
        }
      >
        {copied ? "Copied" : "Copy all"}
      </button>
    </div>
  );
}
