# Phase 27 — User accounts and strong sign-in

**Objective:** a daemon can have many named users. Each one signs in to the web UI with a passkey, or with a one-time code plus TOTP, as [ADR 0062](../adr/0062-accounts-strong-sign-in.md) decides.

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies). Entry needs ADR 0062 accepted.

## Deliverables

- [x] **WebAuthn verifier.** `internal/webauthn` is a foundation package built on the standard library. It has:
  - a CBOR decoder for definite lengths only, with depth and size caps;
  - COSE keys: ES256, EdDSA, and RS256 of at least 2048 bits;
  - authenticator data and client data;
  - registration, with `none` and `packed` attestation;
  - assertion, with the sign-counter rule.

  Fuzz targets: `FuzzDecodeCBOR` and `FuzzParseAuthData`.
- [x] **Store.** Migration `00039_accounts` in both dialects adds `users`, `user_passkeys`, `user_totp` (sealed), `user_codes` and `auth_flows`, and adds `ui_sessions.user_id` and `ui_sessions.method`. Disabling, resetting or deleting a user, or changing their scope, ends that user's sessions in the same transaction. Tests pass on SQLite and Postgres.
- [x] **Accounts.** `internal/accounts` covers:
  - users;
  - enrollment: a passkey and a confirmed TOTP, then recovery codes;
  - passkey sign-in;
  - fallback sign-in: a login code or a recovery code, plus TOTP;
  - managing your own factors, which needs a sign-in within the last 10 minutes;
  - lockout: 5 failures lock an account for 15 minutes;
  - TOTP replay protection.

  The clock and randomness are injected.
- [x] **Config.** `auth.mode` (`token` or `accounts`), `auth.rp_id`, `auth.rp_name` and `auth.origins`, validated: an origin other than `localhost` must be `https`, and the RP ID cannot be an IP address.
- [x] **Service and API.** The service package `internal/service/accountsvc`. The routes:
  - `/api/v1/auth/*`, for enrollment and sign-in, with no authentication but with the CSRF header;
  - `/api/v1/account/*`, for the signed-in user;
  - `/api/v1/users`, which needs `admin`.

  In `accounts` mode, `POST /api/v1/ui/login` refuses tokens, and `POST /api/v1/ui/link` takes a `user` to mint a fallback login code.
- [x] **CLI.** `icaro user add|list|set|disable|enable|reset|remove`, and `icaro ui --user`. `docs/cli.md` is regenerated.
- [x] **Web UI.**
  - **Sign-in** page: passkey sign-in, and the fallback form;
  - **Enroll** page;
  - **Account** page;
  - **Users** page, for admins.
- [x] **Docs.** `docs/accounts.md`, the security model, the README.

## Tests

- Unit tests:
  - the verifier against fixed vectors for every algorithm;
  - every rejection rule: origin, type, challenge, the RP ID hash, UP and UV, the counter, a bad signature, an unknown format;
  - TOTP against the RFC 6238 vectors;
  - lockout and replay.
- Store tests on both dialects.
- API tests for each route's scope, CSRF check and error mapping.

## Exit

- An admin adds a user, and the user enrolls with a real passkey in Chrome, Safari and Firefox.
- The user signs in with that passkey, then with a recovery code plus TOTP.
- Six wrong codes lock the account.
- An API token pasted on the sign-in page is refused.

### Automated, in Chromium

`web/e2e/accounts.spec.ts` runs the exit in CI against the built daemon, in its own `auth.mode: accounts` daemon. Each person gets their own browser context, with Chromium's virtual WebAuthn authenticator: a CTAP2 platform authenticator that holds discoverable credentials and verifies its user. The test computes TOTP codes from the setup key the page shows (RFC 6238). It covers:

- the first admin added with `icaro user add`, then a second user added on the **Users** page;
- both users enrolling: a passkey, an authenticator code, and ten recovery codes;
- signing in with the passkey, with no user name typed;
- signing in with a recovery code plus TOTP, after which the same recovery code is refused;
- an API token pasted on the sign-in page refused, and `POST /api/v1/ui/login` answering `403`;
- five failed sign-ins locking the account: the sixth attempt is refused even with a good recovery code and authenticator code, a passkey is refused too, and `icaro user list` shows the lock.

### Manual, with real passkeys

The virtual authenticator stands in for the platform's. What it cannot show is each browser's own passkey prompt, a hardware or platform authenticator, and Safari and Firefox at all. The manual run checks those:

- [ ] **Chrome**, with the platform passkey (macOS Touch ID, Windows Hello or Google Password Manager) or a security key.
- [ ] **Safari** on macOS, with iCloud Keychain.
- [ ] **Firefox**, with the platform passkey or a security key.

In each browser:

1. Set `auth.mode: accounts`, restart the daemon, and run `icaro user add NAME --scope write`.
2. Open the enrollment link at `http://localhost:<port>`, never `127.0.0.1`: a passkey cannot bind to an IP address. Create the passkey when the browser asks, add the setup key to an authenticator app, and type its code. Save the recovery codes.
3. Sign out, then press **Sign in with a passkey**. The browser offers the passkey without a user name, and asks for user verification (PIN, fingerprint or face).
4. Sign out, then use **Use a one-time code instead** with a recovery code and the app's code.
5. Sign out, and type five wrong codes. The sixth attempt, with a good recovery code, says `sign-in failed`, and `icaro user list` shows the account locked.
6. Paste an API token (`icaro token create --name x`) into the one-time code field: it says `sign-in failed`.
7. Clean up with `icaro user remove NAME --yes`, and remove the passkey from the browser's or the platform's password manager.
