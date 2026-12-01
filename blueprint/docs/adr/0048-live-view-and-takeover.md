# ADR 0048 — Live view and takeover: a person watches and drives a bot's browser

**Status:** Proposed.
- Companion to [ADR 0045](0045-computers.md), [ADR 0046](0046-browser-tools.md) and [ADR 0047](0047-vault.md).
- Adds a frame stream and an input endpoint to the daemon's HTTP API, with no new transport dependency.
- Gated by the latency target of spike S14.

## Context

A bot working in a browser must be watchable, and a person must be able to take over: to solve a CAPTCHA, approve a sign-in on a phone, type an emailed code, sign in to a site with no saved login, or stop a bot that is about to do the wrong thing.

Architecture §3 says events use SSE and that WebSocket waits until it is proven needed.

What the studied projects do:

- **Nod.**
  - **Frames.** It streams CDP screencast JPEGs over a plain chunked HTTP response: each frame is a 4-byte length followed by the JPEG.
  - **Pacing.** The next frame is sent only after the client POSTs an acknowledgement; the browser itself is paced the same way.
  - **Input.** Input goes back as POSTed batches of typed events. Mouse coordinates are fractions of the frame.
  - **Takeover.** The agent requests a takeover with a message, and its turn ends as `waiting`. The person's **Done** queues a resume turn with fixed text.
  - **Secrets.** Frames are withheld during private entry. A password the person typed is offered for saving.
- **OpenBot.**
  - **Transport.** The same screencast goes over a WebSocket inside its remote-desktop tunnel.
  - **Holding the tab.** A takeover holds the tab at the lowest tool layer, so even `close_tab` is refused, and references are invalidated when it ends.
  - **Clipboard.** Page copy reaches a viewer only within a few seconds of that viewer's own input.
  - **No secrets on screen.** Frames are gated on every callback while a secret is on screen.

## Decision

### Watching

Any person who can read the bot (`read` scope) can open its computer's **live view** in the web UI. The view is read-only and shows one tab at a time, with the tab list beside it.

**Frames:**
- **Source.** The supervisor runs `Page.startScreencast` (JPEG, quality 70, scaled to the view) on the watched tab, and acknowledges each frame to Chromium only after the daemon has taken it.
- **Pacing.** Frames are paced at one at least every 33 ms, and only the latest is kept.
- **Sent only while watched.** No frame is sent when nobody watches.
- **Transport.**
  - `GET /api/bots/<bot>/computer/stream?tab=…` returns a long-lived chunked response, `application/octet-stream`.
  - Each frame is a 4-byte big-endian length, then a small JSON header (tab, origin, size, sequence), then the JPEG.
  - The client acknowledges with `POST …/stream/ack {seq}`, and the daemon sends the next frame only after the ack.
  - This is Nod's design: standard HTTP on the existing listener, auth and reverse-proxy path, with pacing built in.
- **Origin.** The origin shown above the view comes from the browser's URL, read by the supervisor, never from the agent.
- **What stops frames.** A protected entry ([ADR 0047](0047-vault.md)) stops frames, and so does the capture scan finding a registered secret. The view shows "private entry in progress" instead.

### Taking over

**Two ways in:**
- **The bot asks.** `browser_handoff {tab, message}` creates a takeover request and ends the bot's current delivery as `waiting`, with the reason `handoff` ([ADR 0044](0044-bot-inbox-and-delegation.md)). The agent is told: "A person has been asked to help with this tab. End your turn now." The request is a card in the bot's conversation, with the message and the live view, and a desktop-app notification.
- **A person takes control.** Any person with `write` scope can take control of a tab at any time with **Take control**.

**The lease.** A takeover is a lease in `computer_takeovers`, with these columns:
- `id`, `bot_id`, `tab`;
- `requested_by`: the bot (with its delivery) or the person;
- `message`;
- `actor`;
- `started_at`, `ended_at`;
- `outcome`: `returned`, `cancelled` or `expired`.

Only one lease per tab is active at a time, and taking it is a compare-and-set. While it is active:
- **every agent tool on that tab is refused at the dispatch layer** with `person_has_control` ([ADR 0046](0046-browser-tools.md)), `browser_close` included;
- a running delivery that touches the tab gets that refusal, and can only wait or end its turn.

**Input.** `POST /api/bots/<bot>/computer/input {lease, inputs: [...]}` takes a batch of events:
- `{mouse: move|down|up, x, y, button?}`, with `x` and `y` as fractions of the last frame;
- `{wheel: dx, dy}`;
- `{text: "…"}`;
- `{key: "Enter" | "Tab" | "Escape" | "Backspace" | "ArrowUp" | …, modifiers?}`, from an allowlist of key names;
- `{navigate: back | forward | reload}`.

The supervisor replays the batch with trusted CDP `Input.*` events, scaled to the viewport. The client coalesces moves, wheel and text.

**Auth for input and acks:**
- the UI cookie plus the `X-Icaro-CSRF` header (ADR 0023);
- `write` scope;
- the lease id.

A request without the active lease id is refused, so two people cannot drive one tab, and a stale page cannot drive it after the lease ends.

**Clipboard.**
- **Paste.** Pasting from the person's clipboard is sent as `text`.
- **Copy.** Copying from the page reaches the person only within 5 s of their own input on that lease, through an explicit **Copy** action.

**Ending.**
- **Return to bot** ends the lease as `returned`:
  - the tab's references are invalidated (revision bump);
  - if the bot asked, a **resume delivery** is queued with fixed text: "The person returned control of the browser tab you handed them. Take a fresh snapshot to see what they did, then continue the request."
- **Cancel** ends the lease as `cancelled` and cancels the waiting delivery.
- **Expiry.** A lease with no input for `computers.handoff_timeout` (default 30 minutes) expires, and so does a bot-requested takeover nobody picked up within its delivery's deadline. A workflow `bot` step's timeout applies.

### Saving a login a person typed

- **Capture.** While a lease is active, the supervisor watches for a person submitting a form that contains an `input[type=password]` on an `https` origin.
- **What it keeps.** It records the username and password fields' values in the daemon's memory only, keyed by the lease, for at most 10 minutes. The password is registered with the computer's redactor at once.
- **Offer.** When the lease ends, the UI offers **Save login to vault** for that origin, unchecked by default. Saving creates a vault login with that exact origin, and optionally a grant to this bot ([ADR 0047](0047-vault.md)).
- **Discard.** Declining, or letting the 10 minutes pass, discards the values. They are never written to disk, logs or the database unless saved.

### What stays out

- **No full-desktop remote control.** Openbox runs in the computer only to host the browser window. Native file pickers are intercepted with CDP (`Page.setInterceptFileChooserDialog`), and print is disabled by policy. A full-desktop view (VNC or WebRTC) is a deferred design: it would need a WebSocket or RFB transport and is not needed to operate websites.
- **No relay, TURN or cloud service.** Nothing leaves the machine. Remote people use the daemon's own authenticated listener (`--listen` plus a token, or a remote host's UI, [ADR 0034](0034-remote-hosts-and-trusted-loopback.md)).
- **No recording.** The browser log ([ADR 0046](0046-browser-tools.md)) is the record of what the bot did.

## Alternatives considered

- **WebSocket for frames and input.**
  - Gains: lower latency, one connection.
  - Against: the standard library has no WebSocket server, so it is a new dependency and a second auth and proxy path. Nod shows the HTTP design is usable. If spike S14 shows input latency above its target, a WebSocket ADR is the documented next step.
- **SSE with base64 frames.**
  - Gains: reuses the event stream.
  - Against: 33% larger frames, and no natural pacing.
- **VNC (x11vnc) with a browser client.**
  - Gains: the whole desktop.
  - Against: it needs a WebSocket bridge, it exposes everything on the display (including during private entry, unless the display itself is blocked), and it gives up per-tab protection.
- **Keeping the agent's tool call open until the person finishes, as OpenBot does.** That works only under the CLI's tool-call timeout, so OpenBot needs a detach and re-attach protocol. Ending the turn and resuming is simpler, and matches one CLI invocation per turn.

## Consequences

- **What people can do.** People can watch any bot's browser and step in at any moment, and a bot can ask for help without holding a container or a tool call open.
- **Takeovers are leased and audited.** Agent tools cannot act on a tab a person holds, and frames never show a vault entry in progress.
- **New API surface:**
  - the frame stream and ack;
  - the input endpoint;
  - take control, return and cancel;
  - the `computer_takeovers` table;
  - the UI's live-view panel and takeover cards;
  - desktop-app notifications for handoffs.
- **The README changes, with new screenshots,** when this ships.
- **Implementation is [Phase 21](../phases/21-computers.md)**; saving a typed login comes with [Phase 22](../phases/22-vault.md).

## Open questions

1. Should watching a bot's live view need `write` rather than `read`, since frames show the signed-in session's pages?
2. Should a bot-requested takeover that nobody answers fail its delivery after `computers.handoff_timeout`, or wait indefinitely like an approval with no deadline?
