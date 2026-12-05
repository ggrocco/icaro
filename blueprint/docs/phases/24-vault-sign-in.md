# Phase 24 — Vault sign-in

**Objective:** bots sign in to websites with saved passwords and two-step codes that the model, the agent's container, logs and the live view never hold. Each use is granted, audited before it starts, claimed once and never replayed. Proposed in [ADR 0055](../adr/0055-vault-sign-in.md), as an amendment to the vault of [ADR 0049](../adr/0049-vault.md) built in [Phase 21](21-vault.md).

**Depends on:** see the [roadmap](../04-roadmap.md#dependencies), which also defines the entry, test, and exit rules every phase follows. Entry also needs:

- ADR 0055 **accepted**, with its open questions settled:
  - the default of `approve_each_use`;
  - concurrent use of one login;
  - an injection delivery for tokens.

  A change to any of them is made in the ADR first, then here.
- [Phase 23](23-computers.md) done.
- Spike **S17** passed.

## Spike S17 — protected entry on real login forms

Run against a set of saved copies of login pages. The fixtures hold no real credentials. Cover:
- plain forms;
- identifier-first forms (username, then password);
- React, Vue and Angular controlled inputs;
- split one-time-code boxes;
- a login inside a frame of another origin;
- a form with a GET method;
- a page that copies the password into its URL.

- [ ] With the CDP steps of ADR 0055, measure how many forms accept the typed value and submit. That means isolated-world arming, an active-element check before each character, `Input.insertText` per character, and `loaderId` checks. Report failures by reason.
- [ ] Confirm that the accessibility tree never exposes a password field's value, and that the post-submit scan finds a value echoed into the page.
- [ ] Confirm that `Fetch` interception fails a navigation whose URL carries the password, in raw, URL-encoded or form-encoded form, before it leaves the computer.
- [ ] The proposed pass criteria:
  - at least 90% of the non-hostile set signs in;
  - every hostile case is refused with its fixed reason;
  - no value appears in any snapshot, log or frame.

## Deliverables

- [ ] **Store** (both dialects):
  - `vault_entries` gains `delivery` (`reveal` by default for existing rows) and `origins_json`;
  - new tables `vault_bot_grants`, `vault_uses`, `vault_approvals` and `vault_key_check`;
  - new `vault_audit` actions: `sign_in` (started, entered, not_entered, uncertain, refused with a reason), `approve`, `takeover_save`.
- [ ] **Sealing.**
  - Entries are sealed with XChaCha20-Poly1305 under the master key, with ADR 0055's associated data (name, kind, delivery, origins) and a version byte.
  - At start, the daemon checks the canary, then re-seals every entry once.
  - An entry that fails to open is audited and refused.
- [ ] **Delivery.**
  - New `login` entries default to `sign_in`. `icaro vault set` gains `--delivery` and `--origin`, and the Vault page shows both.
  - `vault_get` refuses `password` and `totp_seed` of a `sign_in` entry with an audited `sign_in_only` denial. `vault_list` shows each login's delivery.
- [ ] **Bot grants.**
  - `icaro vault grant NAME --bot B [--origin O] [--unattended] [--approve-each-use] [--expires T]` and `revoke`, the API (`admin`), and the Vault page.
  - A bot's MCP socket serves `vault_list` and `vault_get` over its bot grants. Then run `go run ./hack/gendocs`.
- [ ] **Agent tools.**
  - `vault_logins`: granted `sign_in` logins for the tab's origin, with no values.
  - `sign_in`: the checks in ADR 0055's order (authority and origin of the delivery, `approve_each_use` approvals, one automatic use, page, field kinds, field and form origins, GET forms).
  - Then, in order: the audit row written before any value leaves the daemon, the `vault_uses` claim, an RFC 6238 code computed in the daemon, and the values sent over the bridge for one entry.
- [ ] **Protected entry** in the supervisor:
  - hold the tab, refuse agent captures, and close viewers;
  - `Fetch` blocking of value-carrying URLs;
  - per-field focus and isolated-world arming;
  - character-by-character entry with active-element and `loaderId` checks;
  - a guarded submit;
  - post-submit clearing, a DOM scan, and a GET reload when a value is visible;
  - the fixed failure reasons;
  - the `not_entered` and `uncertain` statuses, never replayed;
  - running uses become `uncertain` at startup.
- [ ] **Redaction.**
  - Entered values and person-typed passwords join ADR 0049's redactor set, in all their encoded forms.
  - It applies to snapshots, URLs, titles, dialogs, errors, download names, the browser log, the stream log and step outputs.
  - Captures and viewers are refused while a registered value is visible.
- [ ] **Save from takeover.** A password a person typed during a lease is held in daemon memory for at most 10 minutes and offered as **Save login to vault** (`admin`), unchecked by default. Saving creates a `sign_in` entry with the page's origin and an optional bot grant. Otherwise the values are discarded.
- [ ] **Approvals.**
  - `approve_each_use` parks the delivery.
  - The UI approval card is bound to `(delivery, entry, origin, field kinds)`.
  - The resume delivery enters nothing by itself.
- [ ] **Doctor checks:**
  - the vault canary does not open;
  - a login entry is still on `reveal` (information);
  - a bot grant names a missing bot or entry.

  Each one is mapped in the doctor coverage test.
- [ ] **Docs.**
  - `docs/vault.md`: delivery modes, bot grants and sign-in.
  - [Security](../03-security.md): the vault's new guarantees and their limits.
  - `.github/CODEOWNERS` covers the supervisor's entry code.
  - The README and screenshots.
  - ADR 0055 marked Accepted, ADR 0049's amendment, and the decision index.

## Acceptance criteria

- [ ] A bot signs in to a fixture site with a `sign_in` login and a TOTP code. Afterwards, no value or code appears in:
  - the model's transcript;
  - the bot's stream log or browser log;
  - snapshots and screenshots;
  - viewer frames;
  - the database outside `vault_entries.fields_ct`;
  - the agent container's filesystem.

  A test searches each surface for every encoded form.
- [ ] `vault_get` of the password of a `sign_in` entry is refused and audited, on bot and session sockets alike. A `reveal` entry behaves as in ADR 0049.
- [ ] `sign_in` is refused, entering nothing, for each of these:
  - a lookalike origin;
  - `www.` when it is not listed;
  - a field in a frame of another origin;
  - a password reference that is a text field;
  - a form whose action is another origin;
  - a GET form;
  - a computer under takeover;
  - a bot without a grant;
  - an expired grant.
- [ ] A delivery from a workflow or another bot cannot use a grant that is not `unattended`. A person's delivery can.
- [ ] A second automatic sign-in in the same delivery chain is refused, so a failing login cannot loop.
- [ ] A page that moves focus mid-entry aborts it with `focus_lost`. A page that puts the password into a navigation URL is blocked with `secret_in_url`.
- [ ] Killing the computer or the daemon mid-entry leaves the use `uncertain`. It is never replayed, and the agent is pointed to `browser_handoff`.
- [ ] Moving a ciphertext to another entry, or editing an entry's delivery or origins in the database, makes it fail to open, with an audit row.
- [ ] If the audit write fails, `sign_in` enters nothing.
- [ ] A person signs in during a takeover and saves the login from the offer. A later `sign_in` uses it. Declining leaves nothing on disk.
- [ ] Every new decision has unit tests, the RFC 6238 test vectors pass, and the entry and redaction code has fuzz targets. Store changes pass on SQLite and Postgres, and coverage stays at the [ADR 0025](../adr/0025-coverage-target-and-exceptions.md) targets.

## Where it lives

- Vault changes: `internal/vault` (delivery, origins, bot grants, uses, approvals, sealing) over `internal/store` and `internal/crypto`.
- `sign_in` checks: `internal/computer` (tools) calling `internal/vault`. Protected entry: `internal/computer/host`.
- Redaction: `internal/logs` (encoded variants, a registry per computer).
- CLI, API and UI: `internal/cli`, `internal/api`, `internal/service`, `web/`.
