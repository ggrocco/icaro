# ADR 0055 — Vault sign-in: logins entered into web pages without the agent ever seeing them

**Status:** Proposed.
- **Amends [ADR 0049](0049-vault.md).** It adds:
  - a `sign_in` delivery for login entries, which `vault_get` refuses;
  - exact origins;
  - grants to bots;
  - claim-once use records;
  - sealing bound to each entry.
- Companion to [ADR 0053](0053-computers.md) and [ADR 0054](0054-browser-tools.md).
- Gated by spike S17.

## Context

[ADR 0049](0049-vault.md) gives agents passwords and tokens through `vault_get`, a deliberate exception to "no tool returns a secret value". Every read is audited, but ADR 0049 records the consequence: "an agent that reads a password holds it in its context and can leak it". It also listed "proxy injection only" and "approval on every read" as follow-ups.

For a bot that signs in to websites ([ADR 0051](0051-bots.md)), the password and the two-step code should reach the website's form **and nothing else**:
- not the model's context;
- not the agent's container;
- not logs, screenshots or the live view;
- not a lookalike site;
- not a frame of another origin;
- not a URL.

That is only possible when something other than the agent types the value into a browser the agent cannot read into. That browser is a computer ([ADR 0053](0053-computers.md)).

What the studied projects do:

- **Nod.**
  - **Sealing.** Logins are sealed per item with AES-GCM, with associated data `[purpose, owner, origin, id]`.
  - **Claims.** A claim-once `vault_uses` row is kept per entry. Rows left `running` at boot become `uncertain`, and an uncertain entry is never replayed.
  - **Two reads.** At prepare, the document id and the field origins are bound. At entry, the same document is re-checked, and the focused field's frame `securityOrigin` must equal the login origin.
  - **Typing.** Characters are typed one at a time in an isolated world, only while the armed field keeps focus. TOTP codes are computed on the server.
  - **Redaction.** Every encoded form of the secret is redacted.
  - **Takeover and saving.** Nod hands the person the real page when no saved login fits, and offers to save what they typed.
- **OpenBot.** Its vault protects only against the model: one blob, granted to every agent by default. Its input path adds strong ideas:
  - **Field kinds.** A password is typed only into a password field, and a code only into a code field.
  - **No secrets in URLs.** A navigation whose URL carries the secret is cancelled, and GET forms are refused.
  - **Post-submit scan.** After submitting, it clears the fields and scans the DOM; if the secret is still visible, it reloads with GET.
  - **No scripts.** Fills are refused on origins where agent JavaScript ran.
  - **Fixed failure codes.** Failure reasons come from a fixed list.

## Decision

### Two ways to deliver a login

A `login` entry in `vault_entries` gains a **`delivery`**:

- **`reveal`:** ADR 0049 as it is. `vault_get` returns any field to a granted session. This is for session desktops ([ADR 0050](0050-session-desktop.md)), where the agent types the value itself.
- **`sign_in`:**
  - `vault_get` **refuses** the `password` and `totp_seed` fields, with an audited `denied` row whose reason is `sign_in_only`.
  - `vault_list` shows the entry with `delivery: sign_in`.
  - The only way the values leave the daemon is the `sign_in` tool (below), which has a computer type them.
  - The `username` field stays readable, because sites show it anyway.

New login entries default to `sign_in`; `icaro vault set --delivery reveal` opts out. The migration leaves existing entries on `reveal`, so nothing changes under anyone, and doctor lists login entries still on `reveal`. Token and note entries are unchanged.

**Origins are exact.** A login entry gains `origins`, a sorted list of exact origins:
- `https://host[:port]`, or `http://` only for loopback (tests);
- it is required for `sign_in` delivery, and filled from the entry's `url` when that is an origin;
- no registrable-domain matching and no subdomain wildcard. `https://example.com` does not match `https://www.example.com` or `https://login.example.com` unless that origin is also listed;
- a login whose form lives in a frame of an identity provider lists that origin too.

**TOTP.** The existing `totp_seed` field is normalized from an `otpauth://` URI or a base32 secret: SHA-1, SHA-256 or SHA-512; 6–8 digits; a period of 15–300 s. Codes are computed in the daemon with RFC 6238, when entered.

### Sealing bound to the entry

ADR 0049 seals each entry's fields with NaCl secretbox under the master key, with nothing binding the ciphertext to its row. A writer with access to the database could therefore move a ciphertext to another entry, or flip a login from `sign_in` to `reveal`.

- **New seal.** Entries are re-sealed with XChaCha20-Poly1305 (`golang.org/x/crypto`, already a dependency), with associated data `["icaro-vault-v2", name, kind, delivery, origins…]` and a leading version byte.
- **Effect.** Changing any of those in the database makes the entry fail to open, and the failure is audited.
- **Migration.** The daemon re-seals existing entries once, at start, after a successful canary check. A `vault_key_check` row holds a sealed constant, and the daemon refuses to write vault rows if it cannot open it.

### Grants to bots

A bot is not a profile's session, so it gets its own grants, in a new table, `vault_bot_grants`:

| Column | Meaning |
|---|---|
| `entry`, `bot_id` | The entry, and the bot it is granted to |
| `origins` | A subset of the entry's origins |
| `unattended` | The grant may be used for deliveries that did not come from a person ([ADR 0052](0052-bot-inbox-and-delegation.md)) |
| `approve_each_use` | Every sign-in waits for a person's approval |
| `expires_at` | Optional |
| `created_at`, `created_by` | When, and by whom |

**Who manages grants.**
- As in ADR 0049, grants are managed by `admin` callers only (`icaro vault grant NAME --bot B`, the API, the Vault page). A bot cannot grant itself, and no MCP tool creates a grant.
- A bot's MCP socket serves `vault_list` and `vault_get` over its bot grants. They behave as on a session socket, so a bot can still read a granted token entry. It also serves the sign-in tools below when the bot has a computer.

### The sign-in tools

- `vault_logins {tab}` lists the `sign_in` logins granted to this bot for the tab's current origin: `{name, origin, username_hint, has_totp}`.
- `sign_in {tab, entry, username_ref?, password_ref?, code_refs?, submit_ref?}` enters a saved login.
  - The refs are snapshot references ([ADR 0054](0054-browser-tools.md)).
  - `code_refs` is one reference, or one per digit for split code inputs.
  - At least one of `username_ref`, `password_ref` or `code_refs` is required, so identifier-first forms take two calls.

The daemon checks, in this order, and enters nothing if any check fails:

1. **Authority.**
   - A bot grant covers this entry and the tab's current origin, and has not expired.
   - The delivery's origin is `person`, or the grant is `unattended`.
   - With `approve_each_use`, the daemon creates an approval in `vault_approvals`, bound to `(delivery, entry, origin, field kinds)`. It parks the delivery as `waiting` and tells the agent to end its turn. A person approves in the UI.
     - Approving enters nothing: the resume delivery says "the sign-in to <origin> is approved; take a snapshot and call `sign_in` again".
     - An approval is used once, and expires with its delivery.
2. **One automatic use.** Each `(root delivery, entry, origin, field kind)` gets one automatic entry. A second attempt in the same chain needs a person: an approval, or a takeover ([ADR 0056](0056-computer-takeover.md)).
3. **The page.**
   - The tab's top-level origin is one of the grant's origins.
   - No takeover holds the tab.
   - The tab is not fenced.
   - Each reference resolves in the current document.
4. **Field kinds.**
   - The password goes only into an `input` of type `password`.
   - The username goes only into `text`, `email` or `tel`.
   - Codes go only into a code-like field: `autocomplete=one-time-code`, `inputmode=numeric` with a maximum length of 6–8, or one-character digit boxes.
   - Every field must be enabled, not read-only, and in one frame.
5. **Field origins.** Each field's frame `securityOrigin` is one of the grant's origins.
6. **The form.**
   - When the fields sit in a `<form>`, its resolved `action` must have one of the grant's origins.
   - A form whose method is GET is refused for passwords and codes.

Then the daemon:
- writes a `vault_audit` row (`sign_in`, outcome `started`). This comes **before any value leaves the daemon**; if the write fails, nothing is entered, as ADR 0049's fail-closed rule requires;
- **claims a use**: a `vault_uses` row with status `running`, keyed by the tuple in check 2, inserted with `ON CONFLICT DO NOTHING`;
- opens the entry;
- computes a TOTP code;
- sends the values to the computer's supervisor over the bridge, for this one entry.

### Protected entry, inside the computer

The supervisor performs the entry:

1. **Protect the tab.**
   - Agent snapshots and screenshots of the tab are refused.
   - The tab is held, so agent tools are refused with `private_entry`.
   - The live view is paused ([ADR 0056](0056-computer-takeover.md)).
   - The values are registered with the computer's redactor.
2. **Record the document.** The supervisor records the main frame's `loaderId`.
3. **Block secrets in URLs.** It enables `Fetch` interception for the tab's document and XHR/fetch requests. A request whose URL carries a registered value, in raw, URL-encoded or form-encoded form, fails with `secret_in_url`.
4. **Enter each field.** For each field, in order:
   - **Focus and arm.** It focuses the field with `DOM.focus`. In an isolated world (`Page.createIsolatedWorld`, no universal access) it checks that the deep active element, across the frame chain, is this node and that its frame origin matches, then arms it: `autocomplete=off`, select all, delete.
   - **Type.** It types the value **one character at a time** with `Input.insertText`, re-checking before each character that the active element is still the armed node and that the `loaderId` has not changed. Any change aborts the entry.
5. **Submit, when `submit_ref` is given.**
   - The document must be unchanged.
   - The control must be enabled within 30 s.
   - It must pass ADR 0054's hit test.
   - Then the supervisor sends one trusted click.
6. **After submit.**
   - The supervisor waits up to 5 s.
   - If the same document remains, it clears the filled fields and scans the document in the isolated world: text, attributes, input values, open shadow roots and the URL. If any value is visible, it reloads the tab with GET.
7. **Lift the protection** once the document has changed or the scan is clean. The use becomes `entered`, and a `vault_audit` row records the outcome.

**What the agent gets back:**
- On success: `{entered: true, fields: [...], document_changed: bool}` plus a fresh snapshot, redacted. Never a value.
- On failure: one reason from a fixed list.

**Failure reasons:**
- `not_granted`, `approval_required`, `already_used`, `sign_in_only` (from `vault_get`);
- `wrong_origin`, `wrong_field`, `form_origin`, `get_form`;
- `changed_document`, `focus_lost`, `disabled_submit`, `covered`;
- `secret_in_url`;
- `uncertain`.

**Statuses:**
- **Before the first character,** a failure records `not_entered`.
- **After it,** a failure, a lost bridge or a daemon restart records `uncertain`: "the sign-in may have reached the website; look at the page before trying again". It is never replayed. Uses left `running` at startup become `uncertain`.
- **On an uncertain or failed sign-in,** the agent is pointed to `browser_handoff`.

### Redaction everywhere

For the life of the computer, every value entered, and every password a person typed during a takeover, is registered with the redactor that ADR 0049 already feeds. It covers:
- the raw value;
- its JSON-escaped, URL-encoded, form-encoded and lowercase-percent-encoded forms;
- for codes, the code until it expires.

It applies to:
- snapshots, titles, URLs, dialog text and error text;
- download names;
- the browser log;
- the bot's stream log;
- step outputs.

Captures fail closed: a screenshot or live-view frame is refused when a registered value is visible.

### Saving a login a person typed

When a takeover ends ([ADR 0056](0056-computer-takeover.md)) after a person signed in on an `https` page, the UI offers to save that login. Saving:
- creates a `login` entry with `delivery: sign_in` and the page's exact origin, and optionally a bot grant;
- needs `admin`, as every vault write does;
- writes `set` and `grant` audit rows.

### Codes sent by email or text

Ícaro does not fetch sign-in codes from mail or messages. When a site sends one, the bot hands the tab to a person.

## Threats and what this does not cover

- **The website receives the password.** That is the purpose. A malicious or compromised page **on a granted origin** can read the field it was given. The defence is the exact origin binding and the grant.
- **The session the sign-in creates belongs to the bot.**
  - Its cookies live in the bot's browser profile, so the bot can act as that account on that site.
  - The vault protects the credential, not what the signed-in session can do.
  - The bounds are the computer's egress allowlist, the grant's origins, and approvals around the work.
- **No page scripts.** There is no `evaluate` tool ([ADR 0054](0054-browser-tools.md)), so the agent cannot read cookies, storage or a filled field from page JavaScript.
- **A compromised computer** (a Chrome bug, inside a Kata guest or under gVisor) sees the values it enters, while it enters them. It never holds the master key, other entries, or values for other bots.
- **The daemon** holds the master key and sees every value. It is the trusted computing base, as in ADR 0049.
- **Session desktops still reveal.** `reveal` entries keep ADR 0049's trade-off. Only `sign_in` entries are protected this way.

## Alternatives considered

- **Keep `vault_get` for passwords and rely on the audit.** That is ADR 0049 today: misuse is recorded, not prevented.
- **Fill from inside the agent's container (ADR 0050's desktop).** The agent shares the container with Chrome and CDP, so it can read the field right after it is filled.
- **A private form in Ícaro's UI, whose answer the server types.** Nod built and deleted this in favour of handing over the real page, which works with every login flow.
- **Registrable-domain matching** (OpenBot). Exact origins are stricter and still easy to list.
- **Masking screenshots instead of refusing them** (Nod). Refusing while a value is visible is simpler and fails closed.

## Consequences

- **What the vault guarantees.** Bots sign in with saved passwords and two-step codes that the model, the agent container, logs and the live view never hold. Each use is granted, audited before it starts, claimed once and never replayed.
- **ADR 0049 changes in place:**
  - the `delivery` and `origins` columns on `vault_entries`;
  - bound sealing, with a one-time re-seal;
  - `sign_in_only` refusals in `vault_get`;
  - new audit actions.
- **New state:**
  - tables `vault_bot_grants`, `vault_uses`, `vault_approvals` and `vault_key_check` (both dialects);
  - the `vault_logins` and `sign_in` tools;
  - `--delivery`, `--origin` and `--bot` options on the `vault` commands;
  - doctor checks: the canary does not open; a login is still on `reveal`; a bot grant names a missing bot or entry.
- **When it falls back to a person.** Sites with unusual sign-in flows fail with a fixed reason and fall back to a person. Spike S17 measures how often.
- **Implementation is [Phase 24](../phases/24-vault-sign-in.md)**, after Phase 23.

## Open questions

1. Should `approve_each_use` default to on for new bot grants?
2. Should a login be usable from more than one computer at once, or claimed by one entry at a time?
3. Should a token entry gain an injection delivery, so a bot's CLI calls an API through the [ADR 0028](0028-credential-injection.md) relay without ever reading the token? That was ADR 0049's own follow-up.
