# ADR 0047 — Vault: saved logins entered into web pages without the agent ever seeing them

**Status:** Proposed.
- Companion to [ADR 0045](0045-computers.md) and [ADR 0046](0046-browser-tools.md).
- Adds new tables and a `sign_in` tool.
- Uses the master key of the existing secret store, under a per-item binding.
- Gated by spike S16.

## Context

A bot that operates a website often needs to sign in. The password, and the authenticator seed when the site uses two-step codes, must reach the website's form **and nothing else**:
- not the model's context;
- not the agent's container;
- not logs, screenshots or the live view;
- not a lookalike site;
- not a frame from another origin;
- not a URL.

Ícaro's existing secret store holds API credentials bound to hosts, used by the integration executor and the injection relay. It is the wrong shape for this, because those values are sent in HTTP headers by the daemon, while a login is typed into a page.

What the studied projects do:

- **Nod.**
  - **Sealing.** Logins are sealed per item with AES-GCM, with associated data `[purpose, owner, origin, id]`.
  - **Claims.** A claim-once `vault_uses` row is kept per entry. Rows left `running` at boot become `uncertain`, and an uncertain entry is never replayed.
  - **Two reads.** At prepare, the document id and the field origins are bound. At entry, the same document is re-checked, and the focused field's frame `securityOrigin` must equal the login origin.
  - **Typing.** Characters are typed one at a time in an isolated world, only while the armed field still has focus. TOTP codes are computed on the server.
  - **Redaction.** Every encoded form of the secret is redacted, and captures are masked.
  - **Takeover and saving.** Since its latest design, Nod hands the person the website's real page when no saved login fits, and offers to save what they typed.
- **OpenBot.** The vault holds every item in one blob and grants it to every agent by default, so it protects only against the model, not against the agent process. Its input path adds strong ideas:
  - **Field kinds.** A password is typed only into a password field, and a code only into a code field.
  - **No secrets in URLs.** A navigation whose URL carries the secret is cancelled, and GET forms are refused.
  - **Post-submit scan.** After submitting, it clears the fields and scans the DOM; if the secret is still visible, it reloads with GET.
  - **No scripts.** Fills are refused on origins where agent JavaScript ran.
  - **Fixed failure codes.** Failure reasons come from a fixed list, so page text cannot carry the secret out.

## Decision

### What the vault holds

The v1 vault holds **website logins only**. Payment cards, API keys and notes are left out (see the deferred designs).

`vault_logins` (both dialects) has these columns:
- `id` (`l_…`);
- `label`;
- `origins_json`: a sorted list of exact origins;
- `username_hint`: the first two characters plus "…";
- `has_totp`;
- `ct`: the sealed item;
- `version`: the sha256 of `ct`;
- timestamps.

**The sealed item.** It is `{username, password, totp?}`.
- **Seal.** It is sealed with XChaCha20-Poly1305 (`golang.org/x/crypto`, already a dependency) under a key derived from the daemon's master key for the vault.
- **Associated data.** The associated data is `["icaro-vault-login-v1", id, origins…]`. A ciphertext copied to another row, or whose origins were edited in the database, will not open.
- **Format.** A leading version byte allows a later format change.
- **TOTP seed.** The seed is normalized from an `otpauth://` URI or a base32 secret: SHA-1, SHA-256 or SHA-512; 6–8 digits; a period of 15–300 s.

**Canary.** A `vault_key_check` row holds a sealed constant. At start the daemon opens it, and refuses to write vault rows if it cannot, rather than overwrite them under the wrong key. `icaro doctor` reports the same check.

**Origins are exact.**
- An origin is `https://host[:port]`, or `http://` only for loopback (tests).
- There is no registrable-domain matching and no subdomain wildcard.
- `https://example.com` does not match `https://www.example.com` or `https://login.example.com` unless that origin is also listed.
- A login whose sign-in form lives in a frame of another origin, such as an identity provider, lists that origin too.

### Who can see and change it

- **People manage the vault.** Logins are added, edited, granted and removed only by people:
  - `icaro vault add|list|show|edit|rm --yes|grant|revoke`;
  - the API (`write` scope);
  - a Vault page in the web UI.
- **Entering values.** Values are typed into a terminal prompt with no echo, or into a form in the UI, over the authenticated listener.
- **Showing a value.** Showing a stored password needs `admin` scope and is logged. No list or show output includes a password or seed by default.
- **No MCP route.** There is no MCP tool that reads, writes or lists a value, and no path from chat text into the vault.
- **Saving from a takeover.** The other way in is "Save login" after a person typed one during a takeover ([ADR 0048](0048-live-view-and-takeover.md)).

**Grants bind a login to a bot.** `vault_grants` has these columns:
- `id`, `login_id`, `bot_id`;
- `origins`: a subset of the login's origins;
- `unattended`;
- `approve_each_use`;
- `granted_by`;
- `expires_at`: optional;
- `created_at`.

A login is usable by a bot only through an unexpired grant. **There is no "all bots" default.** A bot cannot grant itself, and no MCP tool creates a grant.

### What the agent sees

`vault_logins {tab}` lists the logins granted to this bot for the tab's current origin: `{id, label, origin, username_hint, has_totp}`. Nothing else about a login ever reaches the agent.

### The sign-in tool

`sign_in {tab, login, username_ref?, password_ref?, code_refs?, submit_ref?}`
- The refs are snapshot references ([ADR 0046](0046-browser-tools.md)).
- `code_refs` is one reference, or one per digit for split code inputs.
- At least one of `username_ref`, `password_ref` or `code_refs` is required, so identifier-first forms take two calls.

The daemon checks, in this order, and enters nothing if any check fails:

1. **Authority.**
   - A grant for this bot and login covers the tab's current origin and has not expired.
   - The delivery's origin ([ADR 0044](0044-bot-inbox-and-delegation.md)) is `person`, or the grant is `unattended`.
   - With `approve_each_use`, the daemon creates an approval bound to `(delivery, login, origin, field kinds)` in `vault_approvals`. It parks the delivery as `waiting` and tells the agent to end its turn. A person approves in the UI.
     - Approving enters nothing: the resume delivery tells the bot "the sign-in to <origin> is approved; take a snapshot and call `sign_in` again".
     - An approval is used once, and expires with its delivery.
2. **One automatic use.** Each `(root delivery, login, origin, field kind)` gets one automatic entry. A second attempt in the same chain needs a person: an approval, or a takeover. A failing sign-in therefore cannot loop.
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
   - A form whose method is GET is refused for passwords and codes, because the values would go into a URL.

Then the daemon **claims a use**:
- it inserts a `vault_uses` row with status `running`, keyed by the tuple in check 2, with `ON CONFLICT DO NOTHING`;
- it reads and opens the item;
- it computes a TOTP code with RFC 6238 at that moment, in the daemon;
- it sends the values to the computer's supervisor over the bridge for this one entry.

### Protected entry, inside the computer

The supervisor, not the daemon's general tool path, performs the entry:

1. **Protect the tab.**
   - Live-view frames and screenshots stop, and snapshots are refused, for the tab.
   - The tab is held, so agent tools are refused with `private_entry`.
   - The secrets are registered with the computer's redactor.
2. **Record the document.** The supervisor records the main frame's `loaderId`.
3. **Block secrets in URLs.** It enables `Fetch` interception for document and XHR/fetch requests from that tab. Any request whose URL carries a registered secret, in raw, URL-encoded or form-encoded form, fails with `secret_in_url`, so a page cannot send the password in a query string.
4. **Enter each field.** For each field, in order:
   - **Focus and arm.** It focuses the field with `DOM.focus`. In an isolated world (`Page.createIsolatedWorld`, no universal access) it checks that the deep active element, across the frame chain, is this exact node and that its frame origin matches, then arms it: `autocomplete=off`, select all, delete.
   - **Type.** It types the value **one character at a time** with `Input.insertText`, re-checking before each character that the active element is still the armed node and that the `loaderId` has not changed. Any change aborts the entry.
5. **Submit, when `submit_ref` is given.**
   - The document must be unchanged.
   - The control must be enabled within 30 s; a disabled one is never clicked.
   - It must pass the hit test of ADR 0046.
   - Then the supervisor sends one trusted click.
6. **After submit.**
   - The supervisor waits up to 5 s.
   - If the same document remains, it clears the fields it filled, then scans the document in the isolated world: text, attributes, input values, open shadow roots and the URL. If any secret variant is visible, it reloads the tab with GET.
   - Capture stays refused while any filled field still holds its value.
7. **Lift the protection** once the document has changed or the scan is clean. The `vault_uses` row becomes `entered`.

**What the agent gets back:**
- On success: `{entered: true, fields: [...], document_changed: bool}` plus a fresh snapshot, redacted. Never a value.
- On failure: one reason from a fixed list, never page text.

**Failure reasons:**
- `not_granted`, `approval_required`, `already_used`;
- `wrong_origin`, `wrong_field`, `form_origin`, `get_form`;
- `changed_document`, `focus_lost`, `disabled_submit`, `covered`;
- `secret_in_url`;
- `uncertain`.

**Statuses:**
- **Before the first character,** a failure records `not_entered`.
- **After it,** a failure, a lost bridge or a daemon restart records `uncertain`: "the sign-in may have reached the website; look at the page before trying again". It is never replayed. Rows left `running` at startup become `uncertain`.
- **On an uncertain or failed sign-in,** the agent is pointed to `browser_handoff`.

### Redaction everywhere

For the life of the computer, every value entered, and every value typed by a person in a password field during a takeover, is registered with a redactor shared by the daemon and the supervisor. It covers:
- the raw value;
- its JSON-escaped, URL-encoded, form-encoded and lowercase-percent-encoded forms;
- for codes, the code itself until it expires.

It applies to everything that leaves the computer:
- snapshots, titles, URLs, dialog text and error text;
- download names;
- the browser log;
- the bot's stream log.

This extends Ícaro's existing log redactor (`internal/logs`) rather than adding another one. **Captures fail closed:** before a screenshot or a live-view frame after the protected document, the supervisor scans visible text for a registered secret and refuses the capture if it finds one.

### Codes sent by email or text

Ícaro does not fetch sign-in codes from mail or messages, and does not keep them. When a site sends one, the bot hands the tab to a person ([ADR 0048](0048-live-view-and-takeover.md)).

### Audit

Every grant, revoke, approval, use (with status) and value display is recorded in `vault_uses`, `vault_approvals` and the daemon's audit log, with the actor, bot, delivery, login id and origin, and never a value. The UI shows a login's history.

## Threats and what this does not cover

- **The website receives the password.** That is the purpose. A malicious or compromised page **on a granted origin** can read the field it was given. The defence is the exact origin binding and the grant.
- **The session the sign-in creates belongs to the bot.**
  - Its cookies live in the bot's browser profile, so the bot can act as that account on that site.
  - The vault protects the credential, not what the signed-in session can do.
  - The bounds are the computer's egress allowlist, the grant's origins, and approvals around the work.
- **No page scripts.** There is no `evaluate` tool ([ADR 0046](0046-browser-tools.md)), so the agent cannot read cookies, storage or a filled field from page JavaScript. If such a tool is ever added, it must carry the scripted-origin rule recorded there.
- **A compromised computer** (a Chromium bug, under gVisor on Linux) sees the values it enters, while it enters them. It never holds the vault key, other logins, or values for other bots.
- **The daemon** holds the master key and sees every value. It is the trusted computing base, as for every other secret.

## Alternatives considered

- **Reuse the existing secret store.** Its values are host-bound for HTTP headers. Logins need origins, field kinds, grants per bot, approvals and use records.
- **Let the agent type the password with `browser_type`.** It puts the value in the model's context and transcript.
- **Show the person a private form inside Ícaro, then type their answer.** Nod built and later deleted this in favour of handing over the real page. Typing on the website itself, in a takeover, is simpler and works with every login flow.
- **A connector to 1Password, Bitwarden or a similar manager.** Useful later, behind the same grants and entry path. v1 keeps the values in Ícaro's own store, under the key it already protects.
- **Registrable-domain matching, OpenBot's default.** It lets a login fill on any subdomain of the site. Exact origins are stricter and still easy to list.
- **Masking screenshots instead of refusing them.** Nod masks with an injected style. Refusing until the document changes is simpler and fails closed.

## Consequences

- **What the vault guarantees.** Bots can sign in to websites with saved passwords and two-step codes without the model, the agent container, logs or the live view ever holding them. Each use is checked, recorded and never replayed.
- **New state:**
  - tables `vault_logins`, `vault_grants`, `vault_uses`, `vault_approvals` and `vault_key_check`, in both dialects;
  - the `vault` CLI;
  - a Vault page;
  - the `sign_in` and `vault_logins` tools;
  - a doctor check.
- **When it falls back to a person.** Sites with unusual sign-in flows fail with a fixed reason and fall back to a person. Spike S16 measures how often that happens on common login forms.
- **Docs.** The vault is a new security boundary. It is added to `03-security.md` and CODEOWNERS when it is built.
- **Implementation is [Phase 22](../phases/22-vault.md)**, after Phase 21.

## Open questions

1. Should `approve_each_use` default to on for new grants, so the first version is "ask every time" and operators relax it?
2. Should a login be usable from more than one computer at once, or claimed by one entry at a time?
3. Which external password managers, if any, should get a connector, and should their items be fetched per use or cached sealed?
