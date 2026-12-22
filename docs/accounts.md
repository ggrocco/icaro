# User accounts: passkeys and two-factor sign-in

By default the web UI is signed in with an API token or the one-time link that `icaro ui` prints ([Web UI](ui.md)). When several people share a daemon, or it is reachable from beyond your machine, turn on **accounts mode**. Each person then signs in as their own user, with a **passkey**, or with a one-time code **plus** a code from an authenticator app. The design is [ADR 0062](../blueprint/docs/adr/0062-accounts-strong-sign-in.md).

## Turn it on

In `~/.icaro/config/icaro.yaml`:

```yaml
auth:
  mode: accounts
```

Restart the daemon. Then:

- The sign-in page asks for a passkey, or a one-time code with an authenticator code. **Pasting an API token is refused.**
- API tokens keep working for the CLI, scripts and MCP clients. They cannot open a browser session.
- The Unix socket is still trusted as you, with `admin` scope. Whoever owns the machine can always add or reset an account.
- Browser sessions that were opened with a token end when the daemon starts.
- If `daemon.ui_trust_loopback` is also on, the loopback UI needs no sign-in at all. The daemon warns about this at start.

## Add a user

```sh
icaro user add ana --display-name "Ana Lima" --scope write
```

This prints an **enrollment link**. It works once and expires after 24 hours. Send it to that person over a channel you trust, because whoever opens it first enrolls. The code is in the link's `#` fragment, so it reaches no server log.

Opening the link takes three steps:

1. **Create a passkey** on that device. The browser asks for a PIN, a fingerprint or a face, because the daemon requires user verification.
2. **Add the account to an authenticator app** (1Password, Google Authenticator, Aegis and others) with the setup key shown, and type the app's current code.
3. **Save the ten recovery codes.** They are shown once.

The account becomes active only when the passkey and the authenticator code both check out.

Scopes mean the same as a token's: `read` can look, `write` can run and change things, `admin` can also manage users, hosts and updates. Admins can do all of this in the UI's **Users** page too.

## Sign in

- **With a passkey:** press **Sign in with a passkey**. There is no user name to type: the browser offers the passkeys it has for this daemon.
- **Without your passkey:** on the machine that runs Ícaro, `icaro ui --user ana` prints a sign-in link with a login code that is valid for two minutes. Open it, then type your user name and your authenticator code. A **recovery code** can stand in for the login code, once each.

A one-time code never signs anyone in alone: the authenticator code is always needed too. A code from the app is accepted once, so wait for the next one if you sign in twice in the same 30 seconds.

After **5 failed sign-ins in a row**, the account is locked for **15 minutes**. Every failure gets the same answer, `sign-in failed`, whichever factor was wrong.

## Manage your own sign-in

The **Account** page lists your passkeys and how this session signed in. From there you can:

- add a passkey, for example on your phone;
- remove a passkey, but never the last one;
- replace the authenticator app;
- make new recovery codes, which replaces the old ones.

These changes need a sign-in within the last **10 minutes**. If yours is older, sign out and sign in again first.

## Lost every factor

An admin runs:

```sh
icaro user reset ana --yes
```

This deletes the user's passkeys, authenticator and recovery codes, signs them out everywhere, and prints a new enrollment link. Other commands:

- `icaro user list` lists users;
- `icaro user set ana --scope read` changes a scope;
- `icaro user disable ana` and `icaro user enable ana` stop and restore an account;
- `icaro user remove ana --yes` deletes it.

Disabling, resetting or removing a user, or changing their scope, ends their browser sessions at once. See the [CLI reference](cli.md#icaro-user).

## Serving the UI under another name

A passkey belongs to a domain name, its **RP ID**, never to an IP address. By default that is `localhost`, so in accounts mode `icaro ui` opens `http://localhost:8787/ui/`, not `127.0.0.1`.

To serve the UI to a team through a TLS-terminating reverse proxy, set the name and the origin the browser sees:

```yaml
auth:
  mode: accounts
  rp_id: icaro.example.com
  origins: ["https://icaro.example.com"]
```

An origin other than `localhost` must be `https`. Passkeys made under one RP ID do not work under another, so changing `rp_id` later means every user has to enroll again (`icaro user reset`).

## What the daemon checks

The passkey verifier is part of Ícaro, written on Go's standard library ([`internal/webauthn`](../internal/webauthn)). It accepts ES256, EdDSA and RS256 (2048 bits or more) keys, and the `none` and `packed` attestation formats. For every passkey ceremony it checks:

- the challenge, which is single use and valid for 5 minutes;
- the origin and the RP ID;
- user presence and user verification;
- the signature;
- the sign counter, refusing a counter that goes backwards as a likely cloned authenticator.

Authenticator secrets are sealed with the daemon's master key. Recovery codes and one-time codes are stored only as hashes. See [Security](security.md).

Signing in with Okta or another OIDC provider is planned. The account model is built for it, but it is not built yet.
