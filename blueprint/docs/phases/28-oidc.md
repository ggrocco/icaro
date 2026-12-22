# Phase 28 — Sign-in with Okta and other OpenID providers

**Objective:** an account of [Phase 27](27-accounts.md) can also sign in at an OpenID provider such as Okta, as [ADR 0063](../adr/0063-oidc-sign-in.md) decides: linked by an admin, bound on first use, and stepped up with the account's passkey when the provider reports no multi-factor sign-in.

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies). Entry needs Phase 27 built and ADR 0063 accepted.

## Deliverables

- [x] **OpenID client.** `internal/oidc` is a foundation package built on the standard library. It has:
  - discovery, with the issuer, endpoint and `S256` checks;
  - the authorization URL with state, nonce and PKCE, and the code exchange (`client_secret_basic`, or a public client);
  - JWT parsing and JWKS keys: `RS256` of at least 2048 bits and `ES256` only;
  - ID token verification: `iss`, `aud`, `azp`, `exp`, `iat`, `nbf`, nonce, and `amr`.

  Fuzz target: `FuzzParseJWT`. `internal/oidc/oidctest` is a fake provider on a loopback test server.
- [x] **Store.** Migration `00040_user_identities` in both dialects. Binding a subject, spending a passkey's counter and opening the session are one transaction. Unlinking ends the sessions the link opened. Tests pass on SQLite and Postgres.
- [x] **Config.** `auth.oidc`: name, label, issuer, client ID, the client secret's name, scopes and MFA methods, validated at load.
- [x] **Accounts.** Start, callback, passkey step-up, link and unlink, and identities in the user view, in `internal/accounts`.
- [x] **Service and API.** `GET /api/v1/auth/oidc/{provider}/start` and `/callback`, `POST /api/v1/auth/oidc/stepup/{begin,finish}`, `POST /api/v1/users/{name}/identities`, `DELETE /api/v1/users/{name}/identities/{provider}`, and the providers in `GET /api/v1/auth/mode`.
- [x] **CLI.** `icaro user link|unlink`; `icaro user list` shows links. `docs/cli.md` is regenerated.
- [x] **Web UI.** A button per provider on the sign-in page, the step-up page, the failure notices, links on the Users page, and the user's links on the Account page.
- [x] **Docs.** The Okta section of `docs/accounts.md`, the security model, the README.

## Tests

- Unit tests of every refusal: algorithm, key, signature, issuer, audience, `azp`, time claims, nonce, discovery and token endpoint errors.
- The whole flow against the fake provider: with and without `amr` MFA, another browser's callback, a reused or expired state, an unverified or unknown email, a bound subject, a disabled user, another account's passkey at the step-up, unlinking mid-flow, the provider down.
- Store tests on both dialects; API tests of each route.

## Exit

- An admin configures an Okta application, links a user, and the user signs in with Okta in a browser; with Okta's MFA off, the passkey step-up runs.
- A callback opened in another browser signs no one in.
- Passkey and fallback sign-in still work with Okta unreachable.
