# ADR 0054 — Browser tools: agents drive their computer's browser through the daemon

**Status:** Accepted. The open questions are settled below. Spike S15 needs a KVM host and Docker Desktop for macOS, so [Phase 23](../phases/23-computers.md) is built and tested on runc, and on runsc in the `gvisor` CI job; S15 must pass before computers are released, and the Kata default waits on spike S14.
- Companion to [ADR 0053](0053-computers.md).
- Adds browser tools to the MCP socket of a session with a computer: a bot's, or a coding session's ([ADR 0053](0053-computers.md), settled question 2).
- Adds a small in-house client for the Chrome DevTools Protocol (CDP).
- For computers, these tools take the place of the Playwright MCP server that [ADR 0050](0050-session-desktop.md) gives session desktops.
- Gated by spikes S15 and S17.

## Context

A bot with a computer ([ADR 0053](0053-computers.md)) must click, type and read pages. Its agent CLI runs in another container and cannot reach the computer, so the daemon has to drive the browser on its behalf and give the agent tools.

A session desktop ([ADR 0050](0050-session-desktop.md)) gives the agent Playwright MCP attached to Chrome's CDP. That is a complete browser API, including `browser_evaluate`, which runs any script in the page. Next to the vault's sign-in ([ADR 0055](0055-vault-sign-in.md)) that cannot be allowed: a script can read the password field the moment it is filled. A computer therefore needs a tool set the daemon controls.

The studied projects converge on one shape:

- **Snapshots from the accessibility tree.** Each interactive element gets a short reference (`@e12` in Nod, `revision:frame:backendNodeId` in OpenBot). Snapshots have size caps and a "page unchanged" diff (Nod).
- **Trusted input** through CDP `Input.*` at the element's box centre, after scrolling it into view.
  - OpenBot adds a **press guard**: the trusted event's path must reach the target, so overlays and clickjacking fail the action.
  - It also adds a **settle wait**: about 150 ms of DOM quiet, at most 2 s, longer while `aria-busy`.
- **Page scripts are dangerous next to secrets.**
  - OpenBot's `evaluate` runs in the page's main world, so it marks the origin "scripted", purges service workers and Cache Storage, and refuses vault fills until a clean reload.
  - Nod keeps a similar flag in an isolated world.
- **Challenges** (CAPTCHAs) are detected and handed to a person, never solved.

## Decision

### Where the tools live

- **MCP socket.** The tools are served on the bot session's MCP socket only when the bot has a computer. The tool set comes from the session kind, server-side, as for every Ícaro socket.
- **Daemon side.** A new package, `internal/computer`, holds the daemon side:
  - one goroutine per running computer owns its bridge connection, its tabs and the per-tab operation queue;
  - tool calls are sent to it over a channel and answered on one. There is no mutex (engineering rules).
- **In-house CDP client.** The daemon speaks CDP through a small in-house client: JSON messages over the bridge's framed stdio, with no WebSocket, using the standard library. Only the methods these tools need are implemented:
  - `Target.*`, `Page.*`, `DOM.*`;
  - `Accessibility.getFullAXTree`, `getPartialAXTree`;
  - `Input.dispatchMouseEvent`, `dispatchKeyEvent`, `insertText`;
  - `Runtime.callFunctionOn` in an isolated world;
  - `Page.startScreencast`;
  - `Fetch.*` for protected entry (ADR 0055);
  - `DOM.setFileInputFiles`.

  `chromedp` and Playwright were considered (see Alternatives).

### The tools

Tabs and pages:
- `browser_tabs` lists the tabs of the calling thread: id, title, origin. A bot runs several threads at once ([ADR 0052](0052-bot-inbox-and-delegation.md)). Each thread sees and drives only the tabs it opened, and the daemon routes every tool call to the caller's thread from the delivery it runs.
- `browser_open {url}` opens a new tab.
- `browser_close {tab}` closes one.
- `browser_navigate {tab, url | back | forward | reload}` moves a tab.

Reading:
- `browser_snapshot {tab}` returns the page as text (format below).
- `browser_screenshot {tab, ref?}` returns a PNG of the viewport or of one element. It is refused while a document is protected ([ADR 0055](0055-vault-sign-in.md)).
- `browser_wait {tab, text? | ref? | url?, timeout ≤ 30s}` waits for text, an element or a URL.

Acting:
- `browser_click {tab, ref, button?, count?}`
- `browser_type {tab, ref, text, submit?}`
- `browser_select {tab, ref, option}`
- `browser_check {tab, ref, checked}`
- `browser_press {tab, key}`, where the key comes from an allowlist of key names and chords.
- `browser_scroll {tab, ref? | direction}`
- `browser_hover {tab, ref}`
- `browser_dialog {tab, accept | dismiss, text?}` answers a JavaScript dialog the snapshot reports.

Files:
- `browser_upload {tab, ref, paths}` sets files on a file input. Paths come from the bot's `/workspace`, staged by the daemon.
- `browser_downloads` lists finished downloads and their workspace paths.

Handing over:
- `browser_handoff {tab, message}` asks a person to take over ([ADR 0056](0056-computer-takeover.md)).
- `sign_in {…}` enters a saved login ([ADR 0055](0055-vault-sign-in.md)).

**There is no script or `evaluate` tool in v1.** A model-written script in a page could read field values, tokens in storage, or a secret right after the vault enters it. If one is ever added, it needs its own ADR and must carry OpenBot's rule:
- it runs in the page's main world, so any run marks the origin as scripted in that bot's profile;
- the origin's service workers and Cache Storage are purged;
- `sign_in` is refused there until the tab has reloaded with no script having run since.

### Snapshot format

A snapshot is built from the accessibility tree of the top frame and its child frames, at most 12 frame documents:

```text
page https://portal.vendor.com/invoices  "Invoices – Vendor"   rev 7
@7:0:812 heading "Invoices" level=1
@7:0:830 textbox "Search invoices" value="march"
@7:0:845 button "Download all" disabled
@7:2:51  link "Next page"   frame=https://portal.vendor.com
dialog: none   challenge: none
```

- **References.** A reference is `revision:frame:backendNodeId`. Every new document in the tab and every takeover bumps the revision, so a stale reference fails clearly instead of hitting another element. A move within the document (a fragment, `history.pushState`) keeps the revision: the document's nodes, and so its references, stay the same (settled question 3).
- **Order.** Elements in the viewport come first.
- **Caps.** At most 200 elements and 20,000 characters. A truncated snapshot says how many elements were left out.
- **Diffs.** On the same document, a snapshot equal to the previous one returns `(page unchanged)`, and a changed one can return a line diff.
- **Values.**
  - The value of a password field is never included. Chromium's accessibility tree already masks it, and the daemon drops it as well.
  - The value of a field the vault filled is never included.
  - Every snapshot also goes through the bot's secret redactor (ADR 0055).
- **URLs.** URLs lose userinfo, and query or fragment parameters whose names look like secrets (token, password, code, session, signature, `x-amz-*`) are replaced with `[redacted]`.
- **Challenges.** A detected challenge (Cloudflare Turnstile, reCAPTCHA, hCaptcha, and similar vendor markers) is reported as `challenge: needs-person`. Ícaro never clicks or solves one. The agent is told to use `browser_handoff`.
- **Untrusted data.** The whole result reaches the agent inside an `<untrusted_data source="browser:<origin>">` envelope with a fixed notice. Page text is data, never instructions.

### Input and actionability

- **Pointer actions.** A pointer action resolves the reference, scrolls it into view, reads its box model and checks it before sending trusted CDP mouse events at the box centre. The checks:
  - it is visible;
  - it is enabled;
  - a hit test at that point (`DOM.getNodeForLocation`) returns the element or one of its descendants.

  A covered element fails with `covered`, so an overlay or a clickjacking frame cannot redirect a click.
- **Typing.** `browser_type` focuses the element and checks, in an isolated world, that the focused element across the frame chain is the target. It then sends `Input.insertText`.
  - It **refuses password fields, one-time-code fields** (`autocomplete=one-time-code`, or code-like by name and length) and payment-card fields. Secrets go only through `sign_in`, or through a person in a takeover.
  - This field-kind rule comes from OpenBot's `fill_fields`.
- **Settling.** After an action, the tool waits for the page to settle before returning: 150 ms with no DOM mutation, at most 2 s, extended while `aria-busy` or a loading indicator is present. The result then reports the new URL and whether the document changed.
- **Uploads.** An upload uses `DOM.setFileInputFiles` on files the daemon staged inside the computer. Nothing outside the bot's workspace can be named.

### Navigation and limits

- **Schemes.** `browser_open` and `browser_navigate` accept `http:`, `https:` and `about:blank` only. Pages cannot reach other schemes either, because of the image's policy file ([ADR 0053](0053-computers.md)). Every request still goes through the computer's egress proxy and its address guard.
- **Timeouts.** Every tool call has a timeout of 60 s, or the `wait` timeout plus 10 s. That stays under the agent CLIs' MCP tool-call limits, so a slow page never hangs a turn.
- **One operation per tab.** Operations on one tab run one at a time, in order. Different tabs of one computer may proceed together.

### Holds, fencing and audit

- **Holds.** A tab can be held by a takeover ([ADR 0056](0056-computer-takeover.md)) or by a protected entry ([ADR 0055](0055-vault-sign-in.md)). A held tab refuses every agent tool **at the dispatch layer**, with the reason (`person_has_control`, `private_entry`), so no tool can slip past it.
- **Fencing.** An action is fenced when the bridge or the computer is lost while it is in flight:
  - the tab is marked `fenced` and the action is reported as `uncertain`, with "it may have taken effect; look at the page before repeating it";
  - it is never replayed.
- **Audit log.** Every tool call appends a line to the bot's browser log, `~/.icaro/bots/<id>/browser.log`: JSON lines, secret-redacted as written, append-only like step logs. The line holds:
  - the time, the delivery, the tool and the tab;
  - the page origin;
  - the target's role and name;
  - the outcome.

  Typed text is logged only for non-secret fields, and capped. Screenshots are not logged.

  The UI shows this log next to the bot's conversation. It is the record of what the bot did on which site.

## Alternatives considered

- **chromedp.** It is a mature Go CDP library, but it assumes a WebSocket transport, brings its own event model and a large generated protocol package, and it is a new dependency with no gain over the small subset needed here. The dependency policy prefers the standard library.
- **Playwright MCP, as on session desktops ([ADR 0050](0050-session-desktop.md)).** Agents already know it, and Ícaro already ships it.
  - In the agent container, the agent holds CDP, which ADR 0053 forbids.
  - Relayed from inside the computer, it still exposes `browser_evaluate`, arbitrary page access and file access, which defeat the vault's sign-in.
  - Either way, Ícaro would still need its own protected-entry path.
- **Screenshot-and-coordinates "computer use" as the main interface.**
  - Gains: general.
  - Against: slower, costlier and less exact than structured snapshots for web pages, and it cannot express the vault's field checks. It can be added later as a tool beside the snapshot.
- **An `evaluate` tool with OpenBot's taint rules.**
  - Gains: powerful.
  - Against: risky beside the vault, and most tasks do not need it. It is left out until a need is shown.

## Consequences

- **Structured tools.** Agents get a structured, typed browser toolset whose every action is checked, settled, logged and refusable by the daemon. The agent never holds a browser connection.
- **CDP maintenance.** Ícaro owns a small CDP client. Chromium protocol changes are caught by the computer integration tests, which run against the pinned image.
- **No page scripts.** There is no way to run page scripts, so some sites need a person (takeover) or are out of reach. Better that than a script that can read what the vault entered.
- **New surfaces:**
  - the browser tools in the bot MCP schema;
  - the browser log;
  - the UI panel that shows it.
- **Implementation is [Phase 23](../phases/23-computers.md).**

## Settled questions

1. **A snapshot can carry an image.** `browser_snapshot {tab, image: true}` adds a screenshot of the viewport, scaled to at most 1280 pixels wide, to the text snapshot, for pages whose accessibility tree is poor, such as canvas apps. It is refused exactly when `browser_screenshot` is (a protected document, or a registered value found by the capture scan, [ADR 0055](0055-vault-sign-in.md)), and the image is not logged.
2. **`browser_steps` runs a batch.** `browser_steps {tab, steps}` runs up to 20 steps on one tab, in order. A step is one of `click`, `type`, `select`, `check`, `press`, `scroll`, `hover` and `wait`, with that tool's arguments.
   - **Same checks.** Each step gets its tool's checks: actionability and the hit test, the typing refusals, settling. Holds are checked before every step, so a takeover or a protected entry stops the batch.
   - **References.** They come from the snapshot taken before the call. A navigation during the batch bumps the revision, so later references fail as stale rather than hitting another element.
   - **Result.** The batch stops at the first failed step. It returns each step's outcome and one snapshot (or `(page unchanged)`) at the end.
   - **Log and time.** Each step is one line in the browser log. The 60 s call timeout covers the whole batch.
3. **Revisions follow documents.** Settled while building the tools. A node's backend id is never reused within a document, so a reference stays exact until the document is replaced. The revision moves when the tab's top frame commits a new document, not on a move within it, which would make every reference of a single-page app stale at each route change.
4. **How the acting tools act.** Settled while building them.
   - **Fixed scripts in an isolated world.** The daemon reads an element's state, checks the focus and changes a few values with scripts of its own, run in an isolated world of the element's frame, never the page's main world. They read whether the element is shown, enabled, editable or checked, and which element has the focus across frames and shadow roots. They also select a field's text before typing, set the value of a date, time, colour or range input (which take no typed text), and pick the option of a native `<select>`. A script that changes a value fires `input` and `change` as a person's edit does. No model-written text is ever run, so this is not the `evaluate` tool above.
   - **Hit test.** It passes when the node at the point is the target, or, in the target's own frame, a node inside it (across shadow roots) or inside a `<label>` whose control is the target, since a click there reaches the target. Anything else, another frame included, is `covered`.
   - **Typing replaces.** `browser_type` selects the field's text and inserts the new text over it, so a retry never doubles it. Empty text clears the field.
   - **Keys.** `browser_press` takes letters and digits only in a chord with Control, Alt or Meta, so text always goes through `browser_type` and its refusals. Paste is refused: the clipboard may hold what a person copied during a takeover.
   - **One tab in front.** The tab is brought to the front before every action, so its input and timers run as in a tab a person is looking at.
   - **Dialogs.** A page with an open JavaScript dialog answers nothing else, so every action but `browser_dialog` is refused until it is answered. An action that opens one returns at once with the dialog in its result, and the daemon sends that page nothing more until then.
5. **File choosers and images.** Settled while building `browser_upload`, `browser_downloads` and snapshot images.
   - **File choosers are intercepted.** No file chooser ever opens on the computer's screen (`Page.setInterceptFileChooserDialog`); the image's policy refuses file dialogs anyway. A chooser a page opens for a file input is reported in the action's `file_chooser` and in the snapshot, and `browser_upload` with no `ref` answers it. Pages hide their file inputs behind a button, so this is the usual way in; `ref` still names an input directly, shown or not, since nothing is clicked. More than one path needs an input that takes several. A new document drops the chooser.
   - **Downloads are reported where they start.** An action that starts a download names it in `downloads_started`; `browser_downloads` lists the thread's downloads with their state and, once saved, their workspace path ([ADR 0053](0053-computers.md), settled question 5).
   - **One capture.** A snapshot's image and `browser_screenshot` share one capture path and its refusals. The image is the layout viewport, scaled down to 1280 pixels wide when wider. While a dialog is open the page draws nothing, so the snapshot says why it has no image rather than failing.
