# ADR 0064 — Sign-in with Okta and other OpenID providers

**Status:** Accepted. Builds on [ADR 0062](0062-accounts-strong-sign-in.md), and replaces its section "Okta and other OIDC providers (later)". Built in [Phase 29](../phases/29-oidc.md).

## Context

ADR 0062 gave a shared daemon named accounts that sign in with a passkey, or with a one-time code plus TOTP. Teams that already run Okta, or another OpenID provider, want people to sign in there: one place to offboard someone, the provider's own MFA and device policy, no extra password. ADR 0062 left room for this: an identity table, a session method `oidc:<provider>`, and a passkey step-up when the provider does not report multi-factor sign-in.

Three choices had to be made:

- **Provisioning.** A provider sign-in could create an account on the fly, or only reach an account an admin made.
- **A provider without MFA.** Okta can be set up to sign people in with a password alone.
- **The other methods.** Provider sign-in could replace passkeys, or sit next to them.

## Decision

### Configuration

Providers are daemon settings, under `auth.oidc`, and only with `auth.mode: accounts` (any `auth.oidc` in token mode is a config error):

```yaml
auth:
  mode: accounts
  rp_id: icaro.example.com
  origins: [https://icaro.example.com]
  oidc:
    - name: okta              # ^[a-z][a-z0-9-]{0,31}$, in URLs and session methods
      label: Okta             # the button: "Sign in with Okta"
      issuer: https://acme.okta.com
      client_id: 0oa1b2c3d4
      client_secret: okta-icaro   # the NAME of an Ícaro secret, never the value
      # scopes: [openid, email, profile]
      # mfa: [mfa, hwk, swk]  # amr values that count as multi-factor
```

- The **issuer** must be `https`, or `http` on a loopback host for tests. Discovery must report the same issuer, endpoints that pass the same rule, and `S256` among the PKCE methods.
- The **client secret** is an Ícaro secret (`icaro secret set okta-icaro --host acme.okta.com`), resolved for the issuer's host at each sign-in. So the value is sealed like every other secret, a rotated secret needs no restart, and a secret scoped to another host cannot be read. A provider without `client_secret` is a public client, protected by PKCE alone.
- The **redirect URI** to register with the provider is `<first auth.origins>/api/v1/auth/oidc/<name>/callback`.

### Protocol

The authorization code flow, with every protection OpenID Connect and OAuth 2.1 offer a confidential web client:

- **PKCE** with `S256`, a fresh 32-byte verifier per sign-in;
- a **state** of 32 random bytes. Its SHA-256 is the ID of a single-use `auth_flows` row (kind `oidc`, valid for 10 minutes) that holds the provider, the nonce, the verifier and the hash of the browser binding;
- a **nonce**, compared in constant time with the ID token's;
- a **browser binding**: `GET /api/v1/auth/oidc/<name>/start` sets an `icaro_oidc` cookie (`HttpOnly`, `SameSite=Lax`, path `/api/v1/auth/oidc/`, 10 minutes) whose hash the flow stores. The callback must bring it back, so a callback URL replayed into another browser (login CSRF, session fixation) signs no one in. `Lax` is needed because the callback is a top-level navigation from the provider's site, which a `Strict` cookie would not reach. The cookie is cleared at the callback;
- the code is exchanged with `client_secret_basic` (the parts form-encoded first, as RFC 6749 §2.3.1 says);
- `Referrer-Policy: no-referrer` and `Cache-Control: no-store` on the start and callback answers.

**The ID token is verified in-house, on the standard library** (`internal/oidc`, a foundation package, like `internal/webauthn`):

- only `RS256` (an RSA key of at least 2048 bits) and `ES256` (P-256); `none`, `HS*` and every other algorithm are refused, whatever the header says;
- the key is the JWKS key with the token's `kid`, or the only key of the right type when the token names none;
- `iss` equals the issuer; `aud` contains the client ID, and when it has several values, `azp` is the client ID;
- `exp`, `iat` and `nbf` hold within a one-minute skew; the nonce matches;
- tokens over 16 KiB, and provider answers over 1 MB, are refused.

Discovery and keys are fetched afresh at each sign-in. There is no cache to keep fresh or to lock, and a key the provider rotated is picked up at once. A JWT is parser input from the network, so `ParseJWT` has a fuzz target (`FuzzParseJWT`). An OIDC library (`coreos/go-oidc`) would bring `go-jose` and `x/oauth2` for the few hundred lines needed here, which the [dependency policy](../05-engineering.md#dependency-policy) argues against.

Requests to the provider are the daemon's own, to an issuer an admin configured, with a 15-second timeout. They do not go through the integration SSRF guard ([ADR 0057](0057-egress-address-guard.md)), which protects against URLs that untrusted manifests and webhooks name.

### Provisioning: link, never create

An admin **links** an existing account to an identity at a provider: `icaro user link NAME --provider okta --email ana@example.com`, or the **Users** page. A provider sign-in never creates an account.

- Links live in `user_identities(user_id, provider, email, subject)`: one link per user and provider, and an email and a subject belong to one user per provider.
- The **first** sign-in at the provider matches the link by email, and only when the ID token's `email_verified` is true. It binds the provider's `sub` to the link, by compare-and-set in the same transaction that opens the session. From then on only the subject matches: a person whose email at the provider changes keeps their account, and someone who later receives a reused address does not get it.
- Only an **active**, unlocked account signs in this way. A pending account has not enrolled a passkey, so it could not complete a step-up; a disabled or locked one is refused.
- `icaro user unlink` removes the link and ends the sessions it opened.

### Multi-factor: trust `amr`, or step up

When the ID token's `amr` claim names a multi-factor method (by default `mfa`, `hwk` or `swk`; `auth.oidc[].mfa` can change the list), the session opens with method `oidc:<name>`.

When it does not, the daemon does not open a session. It stores the verified sign-in in a single-use step-up flow (5 minutes, for that user only) and sends the browser to `#/oidc/stepup/<token>`. There the user confirms with **their own passkey**: the assertion is limited to that account's credentials (`allowCredentials`), and a passkey of another account is refused and counted as a failure of this one. The session then opens with method `oidc:<name>+passkey`. The step-up uses the same sign-counter compare-and-set, lockout and failure answer as a passkey sign-in (ADR 0062).

### Keep every method

Provider sign-in is another button on the sign-in page. Passkey sign-in, and the one-time code plus TOTP fallback, stay as they are. They are the break-glass path when the provider is down or misconfigured.

### Failures

The callback is a browser navigation, so it answers with a redirect, never a body:

- `#/` when signed in;
- `#/oidc/stepup/<token>` for a step-up;
- `#/oidc/unavailable` when the provider, or the client secret, could not be reached;
- `#/oidc/failed` for everything else: a bad state, binding, code or token, an unknown identity, an account that may not sign in.

Which check failed is logged, never shown. A provider failure is not counted against an account, because it may not belong to one.

## Consequences

- Teams can offboard someone at Okta: they can no longer sign in there. Their Ícaro sessions last until they expire (12 hours) or an admin disables or unlinks the account; Ícaro does not receive Okta's logout or deprovisioning events. SCIM and back-channel logout are follow-up work.
- An admin links each person once. There is no just-in-time provisioning and no group-to-scope mapping; scopes stay Ícaro's.
- A provider sign-in is only as strong as the provider's policy, unless the step-up runs. Trusting `amr` means trusting the provider to report it honestly.
- The redirect URI must match `auth.origins[0]`, so a daemon served under several origins registers the first one.
- Every sign-in costs three requests to the provider (discovery, token, keys).
