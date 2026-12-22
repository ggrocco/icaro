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

To also sign in with Okta or another OpenID provider, see [Sign in with Okta](#sign-in-with-okta-or-another-openid-provider).

## Sign in with Okta or another OpenID provider

Accounts can also sign in at an OpenID Connect provider such as Okta, next to passkeys. The sign-in page shows a **Sign in with Okta** button. Passkeys and the one-time code with an authenticator stay, so you can still get in when the provider is down. The design is [ADR 0063](../blueprint/docs/adr/0063-oidc-sign-in.md).

A provider sign-in never creates an account. An admin adds the user as above, the user enrolls a passkey and an authenticator as usual, and the admin then **links** the account to the person's email at the provider.

### 1. Create the application in Okta

In the Okta admin console, create an app integration:

- **Sign-in method:** OIDC - OpenID Connect. **Application type:** Web Application.
- **Grant type:** Authorization Code. Okta's web apps use PKCE when the client sends it, and Ícaro always does.
- **Sign-in redirect URI:** your first `auth.origins` entry followed by `/api/v1/auth/oidc/okta/callback`, for example `https://icaro.example.com/api/v1/auth/oidc/okta/callback`. The last-but-one part is the provider's `name` below.
- **Assignments:** the people who may use Ícaro.

Note the **Client ID** and **Client secret**, and your issuer: `https://<your-org>.okta.com` for the org authorization server, or `https://<your-org>.okta.com/oauth2/default` for a custom one.

### 2. Store the client secret

The secret is an Ícaro secret, bound to the issuer's host, so it is sealed like every other secret and can be rotated without a restart:

```sh
icaro secret set okta-icaro --host acme.okta.com
```

### 3. Configure the provider

```yaml
auth:
  mode: accounts
  rp_id: icaro.example.com
  origins: ["https://icaro.example.com"]
  oidc:
    - name: okta
      label: Okta
      issuer: https://acme.okta.com
      client_id: 0oa1b2c3d4e5f6
      client_secret: okta-icaro
```

`name` is lower case, at most 32 characters, and appears in the redirect URI. Optional keys: `scopes` (default `openid`, `email`, `profile`; it must include `openid`), and `mfa`, the `amr` values that count as multi-factor (default `mfa`, `hwk`, `swk`). Leave out `client_secret` for a public client, protected by PKCE alone. The issuer must be `https`. Restart the daemon.

### 4. Link each person

```sh
icaro user link ana --provider okta --email ana@example.com
```

Or use **Link an identity provider** on the **Users** page. The first time Ana signs in with Okta, Ícaro matches the email, but only if Okta reports it as verified, and from then on it matches Okta's user ID instead. If Ana's email changes at Okta she keeps her account, and nobody who later gets her old address can take it over. `icaro user list` shows each link, and `(not yet used)` until the first sign-in.

`icaro user unlink ana --provider okta --yes` removes the link and ends the sessions it opened.

Only an enrolled, active account can sign in with a provider. A pending, disabled or locked account is refused.

### Multi-factor and the passkey step-up

When Okta's ID token reports a multi-factor sign-in in its `amr` claim, Ana is signed in at once. When it does not, for example because the Okta policy allows a password alone, Ícaro asks for **Ana's own Ícaro passkey** before it opens the session. Requiring MFA in the Okta app's authentication policy avoids the extra step.

The Account page shows how the current session signed in: `okta`, or `okta and passkey` after a step-up.

### What the daemon checks

- The sign-in uses the authorization code flow with PKCE (`S256`), a single-use state valid for 10 minutes, and a nonce.
- The browser that comes back must be the one that started: a cookie set at the start binds the two, so a sign-in link opened by someone else signs no one in.
- The ID token's signature (`RS256` with a 2048-bit or larger key, or `ES256`, with keys from the provider's JWKS), issuer, audience, authorized party, expiry and nonce. The verifier is part of Ícaro, written on Go's standard library ([`internal/oidc`](../internal/oidc)).

A failed provider sign-in shows a generic message; the daemon log says why. Okta's logout and deprovisioning do not reach Ícaro: a session opened through Okta lasts until it expires (12 hours) or you disable or unlink the account.
