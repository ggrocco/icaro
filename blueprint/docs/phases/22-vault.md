# Phase 22 — Vault

**Objective:** bots sign in to websites with saved passwords and two-step codes. The model, the agent's container, logs, screenshots and the live view never hold a value. Every use is granted, checked, recorded and never replayed. Proposed in [ADR 0047](../adr/0047-vault.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs:

- ADR 0047 **accepted**, with its open questions settled:
  - the default of `approve_each_use`;
  - concurrent use of one login;
  - external password managers.

  A change to any of them is made in the ADR first, then here.
- [Phase 21](21-computers.md) done.
- Spike **S16** passed.

## Spike S16 — protected entry on real login forms

Run against a set of saved copies of login pages. The fixtures hold no real credentials. Cover:
- plain forms;
- identifier-first forms (username, then password);
- React, Vue and Angular controlled inputs;
- split one-time-code boxes;
- a login inside a frame of another origin;
- a form with a GET method;
- a page that copies the password into its URL.

- [ ] With the CDP steps of ADR 0047, measure how many forms accept the typed value and submit. That means isolated-world arming, an active-element check before each character, `Input.insertText` per character, and `loaderId` checks. Report failures by reason.
- [ ] Confirm that the accessibility tree never exposes a password field's value, and that the post-submit scan finds a value echoed into the page.
- [ ] Confirm that the `Fetch` interception fails a navigation whose URL carries the password, in raw, URL-encoded or form-encoded form, before it leaves the computer.
- [ ] The proposed pass criteria:
  - at least 90% of the non-hostile set signs in;
  - every hostile case is refused with its fixed reason;
  - no value appears in any snapshot, log or frame.

## Deliverables

- [ ] **Store.**
  - The tables `vault_logins`, `vault_grants`, `vault_uses`, `vault_approvals` and `vault_key_check` (both dialects).
  - Logins are sealed with XChaCha20-Poly1305 under a key derived from the master key, with the ADR's associated data and a version byte.
  - TOTP seeds are normalized.
  - The canary is checked at start; the daemon refuses vault writes on failure.
- [ ] **Management.**
  - `icaro vault add|list|show|edit|rm --yes|grant|revoke`, with values from a no-echo prompt, then `go run ./hack/gendocs`.
  - API routes: `write` scope to manage, `admin` scope (logged) to show a value.
  - A Vault page with logins, grants and a history per login.
  - No MCP route reads or writes a value.
- [ ] **Agent tools.**
  - `vault_logins`: granted logins for the tab's origin, with no values.
  - `sign_in`: the checks in ADR 0047's order (authority and origin of the delivery, `approve_each_use` approvals, one automatic use, page, field kinds, field and form origins, GET forms), then a `vault_uses` claim, an RFC 6238 code computed in the daemon, and values sent over the bridge for one entry.
- [ ] **Protected entry** in the supervisor:
  - hold the tab and withhold frames, screenshots and snapshots;
  - `Fetch` blocking of secret-carrying URLs;
  - per-field focus and isolated-world arming;
  - character-by-character entry with active-element and `loaderId` checks;
  - a guarded submit;
  - post-submit clearing, a DOM scan, and a GET reload when a value is visible;
  - the fixed failure reasons;
  - the `not_entered` and `uncertain` statuses, never replayed;
  - running uses become `uncertain` at startup.
- [ ] **Redaction.**
  - Entered values and person-typed passwords are registered with the shared redactor in `internal/logs`, in all their encoded forms.
  - It applies to snapshots, URLs, titles, dialogs, errors, download names, the browser log and the stream log.
  - Captures are refused when a registered value is visible.
- [ ] **Save from takeover.** A password a person typed during a lease is held in daemon memory for at most 10 minutes and offered as **Save login to vault**, unchecked by default. It can be saved with a grant to the bot, and is discarded otherwise.
- [ ] **Approvals.**
  - `approve_each_use` parks the delivery.
  - The UI approval card is bound to `(delivery, login, origin, field kinds)`.
  - The resume delivery enters nothing by itself.
- [ ] **Doctor checks:** the vault canary does not open; a grant names a missing bot or login. Each one is mapped in the doctor coverage test.
- [ ] **Docs.**
  - `docs/vault.md`.
  - [Security](../03-security.md): the vault as a new boundary, its policies, threats and residual risks.
  - `.github/CODEOWNERS` covers `internal/vault` and the supervisor's entry code.
  - The README and screenshots.
  - ADR 0047 marked Accepted, and the decision index.

## Acceptance criteria

- [ ] A bot signs in to a fixture site with a saved login and a TOTP code. Afterwards, no value or code appears in:
  - the model's transcript;
  - the bot's stream log or browser log;
  - snapshots and screenshots;
  - the live view;
  - the database outside `vault_logins.ct`;
  - the agent container's filesystem.

  A test searches each surface for every encoded form.
- [ ] `sign_in` is refused, entering nothing, for each of these:
  - a lookalike origin;
  - `www.` when it is not listed;
  - a field in a frame of another origin;
  - a password reference that is a text field;
  - a form whose action is another origin;
  - a GET form;
  - a tab under takeover;
  - a bot without a grant;
  - an expired grant.
- [ ] A delivery from a workflow or another bot cannot use a grant that is not `unattended`. A person's delivery can.
- [ ] A second automatic sign-in in the same delivery chain is refused, so a failing login cannot loop.
- [ ] A page that moves focus to another field mid-entry aborts the entry, with `focus_lost` and status `not_entered` or `uncertain` as appropriate. A page that puts the password into a navigation URL is blocked with `secret_in_url`.
- [ ] Killing the computer or the daemon mid-entry leaves the use `uncertain`. It is never replayed, and the agent is pointed to `browser_handoff`.
- [ ] A ciphertext copied to another login row, or a row whose origins were edited in the database, fails to open.
- [ ] A person types a new login during a takeover and saves it from the offer. A later `sign_in` uses it. Declining leaves nothing on disk.
- [ ] Every new decision has unit tests, the RFC 6238 test vectors pass, and the vault and redactor code has fuzz targets. Store changes pass on SQLite and Postgres, and coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets.

## Where it lives

- Vault store, sealing, grants, uses and approvals: a new `internal/vault` package over `internal/store` and `internal/crypto`.
- `sign_in` checks: `internal/computer` (tools) calling `internal/vault`. Protected entry: `internal/computer/host`.
- Redaction: `internal/logs` (encoded variants, a shared registry per computer).
- CLI, API and UI: `internal/cli`, `internal/api`, `internal/service`, `web/`.
