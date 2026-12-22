# ADR 0062 — User accounts with passkeys, TOTP and recovery codes

**Status:** Accepted. Amends [ADR 0023](0023-browser-access.md) (how the browser signs in) and the auth row of the [decision index](../02-decisions-risks.md#decision-index). Built in [Phase 27](../phases/27-accounts.md).

## Context

Today the daemon has no accounts. The Unix socket is trusted as the local user. TCP callers send hashed, scoped API tokens. The web UI is signed in by pasting an API token, or by the one-time link `icaro ui` prints (ADR 0023). This has three problems once a daemon is shared, or reachable from beyond loopback:

- **No identity.** A UI session is named after the token it was opened with, so approvals and audit rows name a token, not a person. Several people who share a daemon share tokens.
- **One factor.** A pasted token is a bearer secret: whoever copies it, from a shell history, a password manager export or a shoulder, signs in. Nothing proves possession of a device or the presence of a person.
- **Phishable.** A token pasted into a look-alike page is gone.

People who run Ícaro on a shared box or behind `--listen` asked for real accounts, phishing-resistant sign-in and a second factor. They expect a corporate identity provider (Okta and other OIDC providers) later.

## Decision

### A new auth mode, off by default

`auth.mode` (daemon setting) is `token` (the default: nothing changes) or `accounts`.

In `accounts` mode:

- The web UI signs in **only as a user account**. Pasting an API token on the sign-in page is refused (`403`), and `icaro ui` no longer mints token-style login codes.
- **Bearer API tokens keep working** for the CLI, scripts and the MCP endpoint, as before. They are machine credentials. They cannot open a browser session.
- The Unix socket stays trusted as the local user, with `admin` scope (architecture §3). That makes the socket the recovery path: whoever owns the machine can always add or reset an account.
- `daemon.ui_trust_loopback` keeps its meaning (ADR 0034). The daemon logs a warning at start when it is on together with `accounts`, because then the loopback listener needs no sign-in at all.
- At start, the daemon ends the browser sessions that were not opened by an account.

### Accounts

A user has:

- a **name**, `^[a-z][a-z0-9._-]{0,63}$`, unique. It is the principal that approvals, audit rows and logs record.
- a display name;
- a **scope**, `read`, `write` or `admin`, which means the same as a token's;
- a **status**, `pending` until enrollment ends, then `active`, or `disabled`;
- a random 32-byte WebAuthn **user handle**, never the name, so a passkey reveals nothing about the account.

Only `admin` callers manage users (`/api/v1/users`, `icaro user`). That includes the socket. Disabling, resetting or deleting a user, or changing their scope, ends all of that user's browser sessions in the same transaction.

### Factors

Sign-in needs one of two things:

1. **A passkey** (WebAuthn), with **user verification required**. A passkey is bound to the daemon's origin, so it cannot be phished. User verification means the authenticator checked a PIN or a biometric. The passkey therefore counts as multi-factor on its own: possession of the authenticator, plus knowledge or inherence.
2. **The fallback:** a **one-time code** together with a **TOTP code** (RFC 6238). The one-time code is either:
   - a **login code** minted on the socket for a named user (`icaro ui --user NAME`), valid for 2 minutes and single use; or
   - one of the user's **recovery codes**, each single use.

   The TOTP code is always required. A one-time code alone never signs anyone in.

**Enrollment registers every factor.** An admin creates a user, and the daemon returns a single-use **enrollment link**, valid for 24 hours. The link carries its code in the URL fragment, so the code reaches no server log and no `Referer`. Enrollment registers a passkey and a confirmed TOTP authenticator. The account becomes `active` only when both are verified. The daemon then shows ten recovery codes once, and stores only their SHA-256.

**After enrollment** the user manages their own factors on the **Account** page:

- add passkeys;
- remove a passkey, but never the last one;
- replace the TOTP authenticator;
- regenerate the recovery codes.

These changes need a **recent sign-in**, within the last 10 minutes. An attacker who rides an older session cannot add a factor of their own.

**Losing every factor** is an admin's job. `icaro user reset NAME` deletes the user's passkeys, TOTP, recovery codes and sessions, sets the account back to `pending`, and mints a new enrollment link.

### WebAuthn profile

The daemon is the relying party.

- **RP ID** is `auth.rp_id` (default `localhost`). An RP ID must be a domain name, never an IP address. That is why `icaro ui` opens `http://localhost:<port>` in `accounts` mode.
- **Accepted origins** are `auth.origins`. By default that is `http://localhost:<ui port>`. An origin other than `localhost` must be `https`.

Registration:

- asks for a discoverable credential (`residentKey: required`), `userVerification: required`, and `attestation: none`;
- accepts ES256 (P-256), EdDSA (Ed25519) and RS256 with a modulus of at least 2048 bits;
- accepts the `none` and `packed` attestation formats. A `packed` signature is verified, but its certificate chain is not, because the daemon trusts no authenticator vendor list. Any other format is refused;
- lists the user's existing credentials in `excludeCredentials`.

Sign-in uses discoverable credentials: there is no user name field, and `allowCredentials` is empty.

Every ceremony checks all of the following:

- `type`;
- the challenge: 32 random bytes, stored hashed, single use, valid for 5 minutes, and compared in constant time;
- the origin, against the accepted list, with `crossOrigin` refused;
- the RP ID hash;
- the UP and UV flags;
- a BS flag without BE is refused;
- the signature, over `authenticatorData ‖ SHA-256(clientDataJSON)`;
- the user handle, when present;
- the **sign counter**. When the stored counter and the new one are both non-zero and the new one does not increase, the credential is refused as a likely clone.

**The verifier is written in-house, on the standard library** (`internal/webauthn`, a foundation package). It needs only a small part of the specification: a definite-length CBOR decoder with depth and size caps, COSE keys of three kinds, authenticator data, and client data. It is parser code that reads untrusted input, so it has fuzz targets, like the other parsers here. Using `go-webauthn/webauthn` would have meant CBOR, JWT and TPM modules for attestation formats the daemon refuses anyway, which the [dependency policy](../05-engineering.md#dependency-policy) argues against.

### TOTP

- SHA-1 (the algorithm every authenticator app supports), 6 digits, a 30-second step, and a window of ±1 step;
- the secret is 20 random bytes, sealed with the master key (the `user_totp` table joins the sealed tables), and shown once as an `otpauth://` URI;
- **replay is refused.** The last accepted step is stored, and a code is accepted only for a later step, by compare-and-set.

### Brute force

- Every failed fallback sign-in increments a per-user counter. After **5** failures in a row, the account is locked for **15 minutes**.
- A failed passkey assertion for a known credential counts the same way.
- A success resets the counter.
- Every failure gets the same answer, `401 sign-in failed`, whichever factor was wrong. Which factor failed is logged, never answered.
- A one-time code is consumed only when the TOTP code is also right. A guessed TOTP code cannot burn a recovery code, and a recovery code cannot be tested without a TOTP code.

### Sessions

The browser session is unchanged: an `HttpOnly`, `SameSite=Strict` cookie, valid for 12 hours, with the CSRF header on mutations (ADR 0023). The row also records the user and the **method** that opened it: `passkey`, `login-code+totp` or `recovery+totp`. The principal of a request in such a session is the user's name and scope.

### Okta and other OIDC providers (later)

> Superseded by [ADR 0063](0063-oidc-sign-in.md), which builds this.

This decision is built so that OIDC can be added without a new session model.

- A future `user_identities(provider, subject, user_id)` table links an IdP subject to an account. An account can be provisioned on first sign-in, or only linked to one an admin created.
- An OIDC sign-in ends in the same `ui_sessions` row, with method `oidc:<provider>`.
- A provider is trusted for multi-factor only when its ID token's `amr` claim says so (`mfa`, `hwk` or `swk`). Otherwise the daemon asks for the account's own passkey as a step-up.

None of this is built now.

## Consequences

- A shared daemon has named users. Every approval and audit row names a person.
- In `accounts` mode, signing in to the browser cannot be phished with a passkey. Every other way in needs two factors.
- Owning the machine (the socket) is still enough to administer accounts. That is deliberate, and it is the recovery path.
- API tokens are still single-factor bearer secrets. They cannot open the UI any more, but a stolen `admin` token can still create a user and enroll it. Tokens are not yet owned by users. Per-user tokens are follow-up work.
- WebAuthn needs a secure context and a domain RP ID. Remote use needs HTTPS and an `auth.rp_id` that matches the public host. A passkey is bound to its RP ID, so changing `auth.rp_id` invalidates every passkey, and users must be reset.
- Some desktop webviews do not offer WebAuthn. The desktop app can use the fallback, or open the system browser.
