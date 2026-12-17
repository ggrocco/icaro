# ADR 0056 — Computer takeover: watching and driving a bot's computer, with control enforced by the daemon

**Status:** Accepted. The open questions are settled below. Spike S15 needs a KVM host and Docker Desktop for macOS, so [Phase 23](../phases/23-computers.md) is built and tested on runc, and on runsc in the `gvisor` CI job; S15 must pass before computers are released, and the Kata default waits on spike S14.
- **Amends [ADR 0050](0050-session-desktop.md).** It reuses the session desktop's viewer and relay for computers, and moves "view-only" from the browser client to the daemon for every desktop.
- Companion to [ADR 0053](0053-computers.md), [ADR 0054](0054-browser-tools.md) and [ADR 0055](0055-vault-sign-in.md).

## Context

A bot working in a browser must be watchable, and a person must be able to take over. Reasons include:
- solving a CAPTCHA;
- approving a sign-in on a phone;
- typing an emailed code;
- signing in to a site with no saved login;
- stopping a bot that is about to do the wrong thing.

[ADR 0050](0050-session-desktop.md) already built most of the viewing path for session desktops:
- **Viewer.** x11vnc on the container's loopback, and an authenticated WebSocket (`GET /api/v1/sessions/{id}/desktop`, `write` scope) that the daemon bridges to it with `docker exec … icaro tcp-relay 127.0.0.1:5900`.
- **Client.** noVNC in the web UI, opened view-only, with **Take control** and **Release control**.
- **Audit.** Every open and close is recorded.

Three gaps matter once a bot, not a person, is the main user of the browser:

1. **View-only is enforced only in the browser client** (noVNC's `viewOnly`). Any client holding a `write` token can send keyboard and mouse events.
2. **Nothing stops the agent while a person drives,** or a person while the agent drives. Both act on the same page at once.
3. **The view shows everything on the display,** including a vault sign-in in progress ([ADR 0055](0055-vault-sign-in.md)).

What the studied projects do:
- **Nod.**
  - **Takeover.** The agent requests a takeover with a message, its turn ends as `waiting`, and the person's **Done** queues a resume turn with fixed text.
  - **Private entry.** Frames are withheld during private entry.
  - **Saving.** A password the person typed is offered for saving.
- **OpenBot.**
  - **Holding the tab.** A takeover holds the tab at the lowest tool layer, so even `close_tab` is refused, and references are invalidated when it ends.
  - **Secrets on screen.** Streams pause while a secret is on screen.

## Decision

### One viewer for desktops and computers

- **Same endpoint shape.** A computer's screen is served like a session desktop's: `GET /api/v1/bots/{bot}/computer/desktop` upgrades to the existing WebSocket and is bridged to the computer's x11vnc with `icaro tcp-relay`, rendered with noVNC on the bot's page.
- **Auth.** Opening it needs `write` scope and the UI's origin and CSRF checks, as in ADR 0050. Opens and closes are audited as `desktop_open` and `desktop_close`.
- **What a computer's x11vnc runs with:** a single shared display, **no clipboard exchange** (`-nosel`), and no file transfer. A person pastes by typing.

### Control is enforced by the daemon

The daemon's relay **parses the client's side of the RFB protocol**: the handshake, then each client message, by type and length.

- **Passed through:** `SetPixelFormat`, `SetEncodings` and `FramebufferUpdateRequest`.
- **Passed only while the connection holds the control lease (below):** `KeyEvent` and `PointerEvent`. Otherwise they are dropped.
- **Refused:** `ClientCutText`, and any unknown message type, which closes the connection.

This applies to **session desktops too**: ADR 0050's **Take control** becomes a lease request to the daemon instead of a client-side toggle. The parser is small, uses the standard library, and is fuzzed.

### Takeover is a lease

Only one person, or the agent, controls a computer at a time. A takeover is a lease in `computer_takeovers`, with these columns:
- `id`, `computer_id` (the lease is the computer's, so a session desktop's works the same way);
- `requested_by`: the bot, or the person who took control unasked;
- `delivery_id` and `tab`: the delivery whose `browser_handoff` asked, and the tab it brought to the front;
- `message`;
- `actor`;
- `status`: `requested` (waiting for a person), `active` or `ended`; at most one is open per computer;
- `created_at`, `started_at`, `ended_at`;
- `outcome`: `returned`, `cancelled` or `expired`.

**Taking the lease.** The lease is taken with a compare-and-set, and is bound to the viewer connection that took it. While it is active:
- **every agent browser tool on that computer is refused at the dispatch layer** with `person_has_control` ([ADR 0054](0054-browser-tools.md)), `browser_close` included;
- a running delivery gets that refusal, and can only wait or end its turn;
- the viewer's keyboard and pointer events pass the relay. Other viewers stay view-only.

**Two ways in:**
- **The bot asks.** `browser_handoff {tab, message}` brings that tab to the front, creates a takeover request, and ends the bot's current delivery as `waiting` with the reason `handoff` ([ADR 0052](0052-bot-inbox-and-delegation.md)). The agent is told: "A person has been asked to help with this tab. End your turn now." The request shows as a card in the bot's conversation, with the live view and the message, and as a desktop-app notification.
- **A person takes control.** **Take control** in the viewer takes the lease at any time.

**Ending.**
- **Return to bot** ends the lease as `returned`:
  - every tab's references are invalidated (revision bump);
  - if the bot asked, a **resume delivery** is queued with fixed text: "The person returned control of the browser you handed them. Take a fresh snapshot to see what they did, then continue the request."
- **Cancel** ends it as `cancelled` and cancels the waiting delivery.
- **Expiry.** A lease with no input for `computers.handoff_timeout` (default 30 minutes) expires. A bot-requested takeover nobody picks up expires with its delivery's deadline; a workflow `bot` step's timeout applies.
- **Lost connection.** Closing the viewer connection that holds the lease releases it as `cancelled`.

Lease starts and ends are audited with the actor.

### A sign-in pauses the view

While the supervisor performs a protected entry ([ADR 0055](0055-vault-sign-in.md)):
- the daemon **closes every viewer connection to that computer and refuses new ones**;
- the viewer shows "private entry in progress" and reconnects automatically when the entry ends.

No takeover can start during an entry, and no entry can start during a takeover.

**Capture-scan refusal.** The capture scan of ADR 0055 can find a registered secret visible on a later page. When it does, the daemon refuses viewer connections until the document changes, as for agent screenshots.

### Saving a login a person typed

- **Capture.** While a lease is active, the supervisor watches, through CDP, for a person submitting a form that contains an `input[type=password]` on an `https` origin.
- **What it keeps.** It records the username and password fields' values in the daemon's memory only, keyed by the lease, for at most 10 minutes. The password is registered with the computer's redactor at once.
- **Offer.** When the lease ends, the UI offers **Save login to vault** for that origin, unchecked by default. Saving needs `admin` ([ADR 0055](0055-vault-sign-in.md)).
- **Discard.** Declining, or letting the 10 minutes pass, discards the values. They are never written to disk, logs or the database unless saved.

### What stays out

- **No relay, TURN or cloud service.** Remote people use the daemon's own authenticated listener, or a remote host's UI ([ADR 0034](0034-remote-hosts-and-trusted-loopback.md)).
- **No recording.** The browser log ([ADR 0054](0054-browser-tools.md)) records what the bot did.
- **No agent-visible view.** The agent sees pages only through ADR 0054's snapshots and screenshots, which follow the same refusals.

## Alternatives considered

- **A per-tab CDP screencast over HTTP** (Nod), instead of VNC.
  - Gains: per-tab, and frames can be withheld precisely.
  - Against: Ícaro already ships the VNC viewer, the WebSocket and the relay (ADR 0050). Reusing them keeps one viewer for desktops and computers. Pausing the whole view during an entry is coarse but safe.
- **Keep view-only in the client** (ADR 0050 today).
  - Gains: no parser.
  - Against: any `write` token can then drive the screen while a bot works, with nothing recorded about who held control.
- **Keeping the agent's tool call open until the person finishes** (OpenBot).
  - Gains: fewer turns.
  - Against: it is bounded by the CLI's tool-call timeout and needs a detach protocol. Ending the turn and resuming matches one CLI invocation per turn.
- **Clipboard sync with a time window** (OpenBot).
  - Gains: copy and paste.
  - Against: it needs parsing of the server's side of RFB, and the clipboard is a leak path. Typing covers what a takeover needs.

## Consequences

- **What people can do.** People watch any bot's computer and step in at any moment, and a bot asks for help without holding a container or a tool call open.
- **Control is a server-side lease, for computers and session desktops alike.** Who drove the screen, and when, is in the audit trail.
- **Sign-ins are never on screen for viewers.**
- **New state:**
  - the RFB client-message filter in the relay (with a fuzz target);
  - the `computer_takeovers` table;
  - the bot computer viewer endpoint;
  - `browser_handoff`;
  - takeover cards and notifications;
  - the save-login offer.
- **The README and screenshots change** when this ships.
- **Implementation is [Phase 23](../phases/23-computers.md)**; the save-login offer comes with [Phase 24](../phases/24-vault-sign-in.md).

## Settled questions

1. **Watching needs `write`, as taking control does.** A computer's screen can show anything its bot is signed in to, which is more than a `read` token sees anywhere else. Every viewer open stays audited.
2. **An unanswered handoff waits, like an approval.** A takeover request has no timeout of its own. It ends when a person takes it, when a person cancels it, or at its delivery's own deadline (a workflow `bot` step's timeout). While it waits, the computer may idle-stop; opening the viewer starts it again. `computers.handoff_timeout` applies only to an active lease with no input.
3. **A lease is bound to a viewer connection by an id the client draws.** The viewer's WebSocket URL carries `?viewer=ID`, 16 to 64 random URL-safe characters, new for each connection. A take names that id and must come from the person who opened it. The relay's filter asks that connection, for each key and pointer event, whether it holds the lease now; a connection opened without an id stays view-only. The same person taking control from a second window moves the lease to it.
4. **A lease lost without a person deciding files the bot's request again.** A viewer that disconnects, a lease that expires without input, and a daemon restart (every lease active at start is released) end the lease as `cancelled` or `expired`, and the bot's request waits again with the same delivery, tab and message. Only an explicit Cancel, or the delivery's own end, ends the request. So an unanswered handoff waits like an approval, as settled question 2 says.
5. **A resumed delivery is the waiting one, queued again.** See ADR 0052's amendment "waiting and resuming as built": the resume text is a message in the thread, and the delivery keeps its id, step and callers.
6. **A step's deadline expires the request.** Cancelling a waiting delivery from its workflow step (a timeout, or the run's cancel) ends its takeover as `expired`; a person's cancel ends it as `cancelled`.
7. **A session desktop's lease lives in the daemon's memory** until session desktops move onto computers: no bot waits on one, so it has no request and no row. Its start and end are audited like a computer's, and its Cancel is a return.
8. **The filter allows drawing encodings only.** `SetEncodings` is rewritten to keep the encodings that draw the screen (raw, copy-rect, RRE, hextile, the tight, ZRLE and JPEG families) and the pseudo-encodings for the cursor, desktop size and name, quality and compression. Any other pseudo-encoding, such as continuous updates, fences, extended desktop size or QEMU key events, is dropped, so the server never offers the client messages that would need them. The client's shared flag is forced on, so one viewer never disconnects another.
9. **Ending a lease makes the agent look again.** Every end of a lease a person held bumps the revision of every tab of that computer, so the agent's references from before fail as stale.
