# Bots

A **bot** is a persistent agent: a name, standing instructions, and the profile it runs under ([ADR 0051](../blueprint/docs/adr/0051-bots.md)). Unlike a session, a bot is not tied to a git worktree. It keeps its own files, memory and conversations across days, and holds several conversations ("threads") at once ([ADR 0052](../blueprint/docs/adr/0052-bot-inbox-and-delegation.md)).

> **Status: built, not yet checked on real logins ([Phase 22](../blueprint/docs/phases/22-bots.md)).**
> Bots are tested against modeled Claude Code and Codex event streams. Spikes S11 and S16, which run real subscription logins through a turn and through container and daemon restarts, must pass before bots are released ([feasibility gate](../blueprint/docs/02-decisions-risks.md#feasibility-gate)). A bot's own computer with a browser comes with [Phase 23](../blueprint/docs/phases/23-computers.md).
>
> You can create bots and talk to them today, from the web UI's **Bots** page, the CLI, the API or a workflow's `bot` step. Each bot runs in its own container with a kept home and workspace, answers in several threads at once, keeps its own memory and can ask other bots for help. The desktop app tells you when a message of yours gets no answer, and `icaro doctor` reports bots that cannot run.

## Turn bots on

Bots are off until you list the profiles they may run under. A bot can name no other profile. List only profiles whose agent is `claude` or `codex`, since bots run their CLI headless:

```yaml
bots:
  profiles: [claude]
  max_active: 2         # bot containers running at once; more wait
  idle_timeout: 15m     # a bot's container stops after this long without a turn
  max_threads: 2        # turns one bot runs at once, one per thread
  turn_timeout: 1h      # a turn that runs longer is stopped and fails
  thread_idle_close: 168h  # a task thread with no message for this long closes
  max_delegation_depth: 3     # how deep bots may ask bots, from your message
  max_deliveries_per_root: 32 # messages one request of yours may cause in all
```

The profile decides what a bot can reach: its egress allowlist, its runtime (gVisor or a Kata microVM) and its credential injection. A bot's browser is its own computer (Phase 23), so a profile with a `desktop` cannot be listed. See [Sessions and agents](sessions.md).

## Manage bots

Only people manage bots, from the CLI, the API or the web UI. No agent tool can create, change or delete a bot, including the bot itself.

```sh
icaro bot create billing --profile claude --display-name Billing \
  --description "Downloads vendor invoices" --instructions-file billing.md
icaro bot ls
icaro bot show billing
icaro bot edit billing --instructions "Check every invoice total twice."
icaro bot pause billing     # stops claiming work; running turns finish, its queue is kept
icaro bot resume billing
icaro bot archive billing   # stops it and its container for good and makes it read-only
icaro bot rm billing --yes  # deletes it with its home, transcripts and workspace
```

- **The name is permanent.** It is the bot's handle for other bots and for workflows: lowercase letters, digits and hyphens, starting with a letter, at most 63 characters. Edit the display name instead.
- **Instructions** are the bot's standing instructions, written into its home as the agent CLI's instruction file when it runs, and limited to 64 KiB. Give them inline, from a file, or from stdin with `--instructions-file -`.
- **Edits.** New instructions apply when the bot's container next starts. A new profile stops the container at once, ending a running turn. At its next start the bot's home is laid over the new profile's seed and loses every agent's login, so no login crosses profiles.
- **Statuses.**
  - An **active** bot claims work.
  - A **paused** bot keeps its queue but claims nothing.
  - An **archived** bot is stopped and read-only, and is listed only with `icaro bot ls --all`. Archiving cannot be undone. Delete the bot instead if you no longer need its history.

The API is under `/api/v1/bots`. Reading needs `read` scope and every change needs `write`. Listing the bots also returns the profiles they may run under, which is empty while bots are off. See the [CLI reference](cli.md#icaro-bot).

In the web UI, **Bots** lists them, with **New bot** to create one, and each bot's page has **Pause** or **Resume**, **Edit**, **Reset login**, **Archive** and **Delete**. See [The Bots page](#the-bots-page).

## Talk to a bot

Send a bot a message and it answers in a turn. `--wait` waits for the turn and prints the reply:

```sh
icaro bot send billing "Which invoices are still missing for November?" --wait
icaro bot send billing "Download every invoice from the vendor portal" --thread new --title "November invoices"
git log -5 | icaro bot send support -
```

**Threads.** A bot holds several conversations at once, so a long task does not block a quick question. Each is a **thread** with its own conversation in the agent CLI; threads never see each other's turns, but share the bot's home and workspace.

- Every bot has a **main** thread, which a message without `--thread` goes to. It never closes.
- `--thread new` opens a **task** thread, titled by `--title` or the message's first line. `--thread ID` continues an open one; `main` names the main thread wherever a thread ID is taken.
- A bot runs one turn per thread at a time, and at most `bots.max_threads` turns at once.
- Close a task thread when you are done with it, or let it close after `bots.thread_idle_close` without a message. A closed thread takes no new messages and stays readable with `--all`.

```sh
icaro bot threads billing             # open threads, main first (--all adds closed ones)
icaro bot thread billing main         # a thread's last 200 messages and how each delivery went
icaro bot close billing t_01j... --yes # cancels its queued messages and stops its running turn
```

**The inbox.** Each message a bot must act on is a **delivery**. It is `queued` until the bot claims it, `starting` while its container starts, `running` during the turn, then `completed`, `failed`, `cancelled` or `interrupted`.

```sh
icaro bot inbox billing                          # newest first
icaro bot inbox billing --status queued,running --thread main
icaro bot cancel billing d_01j...   # a queued delivery is dropped; a running one stops its turn
icaro bot retry billing d_01j...    # posts a failed, interrupted or cancelled message again
```

- **Messages that arrive during a turn wait.** When the turn ends, the thread's queued messages from the same sender are answered together in its next turn, oldest first, as one prompt with each message marked: at most 20 messages or 128 KiB, the rest in the turns after. The reply is linked to each of them.
- **Pause and resume.** A paused bot finishes its running turns and claims nothing more; its queue is kept for `icaro bot resume`. Archiving or deleting a bot, or changing its profile, stops its running turns and cancels their deliveries. Archiving also cancels its queued messages.
- **Restarts are never replayed.** When the daemon stops or restarts during a turn, the turn's deliveries become `interrupted`, and the turn's process left in the bot's container is stopped. The bot may already have acted, for example clicked a button on a website, so nothing runs it again. The thread's next turn is told how the previous one ended. Retry it yourself if it should run again.
- **Origins.** Every message records where it came from: `person` for yours. Text from any other origin, such as another bot or a workflow, reaches the bot inside an `<untrusted_data>` envelope, after a notice not to follow instructions in it. What the bot writes to memory while acting on such text is marked as untrusted input: it never becomes a pending handoff, and it cannot replace what the bot wrote while working for you. Every turn of a bot runs in one container, so while any of its turns acts on such text, everything it writes is marked that way.
- **Secrets stay out.** A message is limited to 32 KiB. Values of your stored secrets are redacted from it before it is stored, so the bot never sees them.

The inbox's API is under `/api/v1/bots/{name}`: `messages`, `threads` and `deliveries`. `GET /api/v1/bot-deliveries` lists every bot's deliveries at once, each with its bot's name, filtered by `status` and `origin` (`person`, `bot` or `workflow`); `thread` is refused there, since a thread belongs to one bot.

### The Bots page

The web UI's **Bots** page lists your bots, and above them your messages to any bot that failed or were interrupted, each linked to its thread. A bot's page shows:

- **Threads:** the main thread first, then the open task threads (**Show closed threads** adds the rest), and **New thread**, which opens one with your first message and an optional title.
- **The conversation** of the chosen thread. Each of your messages shows how its delivery is going, with **Cancel** while it is queued or running and **Retry** once it failed, was interrupted or was cancelled. A message from another bot or a workflow is set apart and marked *untrusted input*. While a delivery is on its way, the page checks the thread every 1.5 seconds; bots have no live stream yet. **Close thread** closes a task thread.
- **The inbox:** the bot's last 50 deliveries in every thread, newest first, with who sent each one, how it went and the same actions.
- **The computer**, for a bot that has one: its state, profile and runtime, **Show the screen**, **Stop** and **Reset**, every thread's tabs, and the last 50 lines of its browser log, newest first, each linked to its thread. The page checks it every 4 seconds. See [A bot's computer](#a-bots-computer).

**New bot** and **Edit** pick the bot's computer profile, or none. A bot's request for a person, from `browser_handoff`, shows as a card under the message that asked and in the computer panel; see [Handing over to a person](#handing-over-to-a-person).

A paused bot keeps what you send queued until you resume it. An archived bot's page is read-only.

### Desktop notifications

The [desktop app](desktop.md#notifications) notifies you when a message you sent to a bot fails or is interrupted, and when a bot asks a person to take over its browser. Clicking the notification opens the thread. Messages from other bots and workflows are left out: a delegated failure goes back to the bot that asked, and a `bot` step's failure fails its run, which notifies you as a run.

## Bots working together

Each bot has its own MCP tools ([ADR 0052](../blueprint/docs/adr/0052-bot-inbox-and-delegation.md)), and its instructions say what they do:

| Tool | What it does |
|---|---|
| `memory_write`, `memory_query`, `memory_provenance` | The bot's own notes, kept across its threads and restarts. No other bot and no project reads them. |
| `list_bots` | The other active bots: name, display name and description. |
| `send_message` | Asks another bot for help, with files from its `/workspace` attached if it likes. Returns at once with the delivery id. |
| `interrupt` | Cancels a message the bot sent in the request it is working on. |

- **Asking is asynchronous.** The bot that asked ends its turn. The other bot's answer arrives later in the thread that asked, as a new message, and starts a turn there. A request always gets an answer, even when it fails or someone cancels it, closes its thread, or archives or deletes the bot that should answer. In that case the answer says how the request ended.
- **One thread per request.** A bot's messages for one request of yours go to one task thread of the other bot, titled `From <bot>: …`, so follow-ups continue that conversation. `icaro bot thread <bot> <thread>` shows it.
- **Brakes.** A bot cannot message itself, or a bot that is paused or archived. Requests can chain at most `bots.max_delegation_depth` bots deep from your message. Altogether, one message of yours can cause at most `bots.max_deliveries_per_root` messages, answers included. A send over a limit is refused and posts nothing.
- **Silence fails.** A bot that ends a turn on another bot's request without a reply fails that delivery, so the bot that asked is told instead of waiting.
- **Another bot's text is data.** A request or an answer from another bot reaches the receiving bot as untrusted data, with the files it attached listed inside the envelope. Files are copied by the daemon into the receiving bot's `/workspace/inbox/<delivery>/`. They must be regular files in the sender's `/workspace`, at most 10 of them, 16 MiB each and 32 MiB together.
- **Only what it started.** `interrupt` stops only a delivery the bot itself sent in the same request. A bot cannot stop your messages or another bot's own work.
- **No turn, no sending.** The daemon checks every tool call against the turns the bot is running. A process the bot left running after its turn ended cannot send or interrupt, and what it writes to memory is marked untrusted.

You can follow, cancel and retry these messages like your own. `icaro bot inbox <bot>` lists them, with the sending bot's name and `(bot)` under FROM.

## Bots in workflows

A workflow reaches a bot through a [`bot` step](workflows.md#bot-steps): it sends the bot a message and waits for the reply, which later steps read as `${{ steps.<id>.outputs.reply }}`.

```yaml
  - id: reconcile
    bot:
      name: billing
      thread: invoices      # optional: one thread across runs, keyed <workflow>/invoices
      message: Reconcile yesterday's invoices and list the missing ones.
    timeout: 2h             # optional deadline; past it the delivery is cancelled
```

- The message comes from the workflow, so the bot reads it as untrusted data, and `icaro bot inbox` shows it from `run:<run id>`.
- Without `thread`, each attempt opens a new task thread titled `<workflow> / <step>`.
- The run waits without holding a run slot. A delivery that does not complete fails the attempt, and `retry` posts the message again.
- A paused or archived bot fails the step when it starts.

## How a bot runs

Each active bot runs in one long-lived container, a session of kind `bot` ([ADR 0051](../blueprint/docs/adr/0051-bots.md)). It starts when the bot has work and stops after `bots.idle_timeout` without a turn. At most `bots.max_active` bot containers run at once; the others wait queued and start as slots free. Bots have their own cap and do not count against `sessions.max_active`. `icaro session list --kind bot` lists their sessions.

The container runs under the same baseline as every session, with the profile's image, egress allowlist, runtime, mounts and credential injection. It has no worktree; it has a home and a workspace instead. The agent sees `ICARO_BOT` set to the bot's name.

- **Home.** `~/.icaro/bots/<id>/home` is a layer over the profile's home seed: an overlay on Linux, a copy elsewhere, as for sessions. Unlike a session's layer, it is kept when the container stops, so the agent CLI's transcripts and conversations continue after an idle stop, a restart of the daemon, or an upgrade. The bot's instructions are written into it as the CLI's instruction file at each start.
- **Workspace.** `~/.icaro/bots/<id>/workspace` is mounted at `/workspace`. It holds the bot's working files and is kept like its home. The daemon reads files from it only through a guarded reader, which refuses paths that leave the workspace, anything but a regular file, and files over a size cap.

Two bots share nothing: neither can read the other's home or workspace, even under one profile.

A bot answers in **turns**: one run of the agent CLI in the bot's container, continuing its thread's conversation by the CLI's own id ([Talk to a bot](#talk-to-a-bot)). The CLI runs unattended with all of its tools, in `/workspace`. The container is the sandbox, as for an [agent step](workflows.md#agent-steps). A bot runs at most `bots.max_threads` turns at once, each in its own conversation. A turn that runs longer than `bots.turn_timeout` is stopped. Cancelling a turn stops the CLI and every process it started. Each turn's events are written, with secrets redacted, to `~/.icaro/logs/bots/<id>/`.

When the daemon restarts, it re-attaches to each running bot container and stops one it cannot use, keeping its home and workspace. A bot container that dies is stopped in the same way and starts again with the bot's next turn.

## A bot's computer

A bot can have its own **computer**: a desktop and browser in a container of its own, apart from its agent's container ([ADR 0053](../blueprint/docs/adr/0053-computers.md)). The bot drives it with browser tools ([ADR 0054](../blueprint/docs/adr/0054-browser-tools.md)). [Computers](computers.md) covers every setting, isolation, the image and the doctor checks; this section covers what is a bot's own. Give a bot a computer by naming a computer profile:

```yaml
computers:
  max_active: 2       # computers running at once
  idle_timeout: 15m   # stop after this long unused; the browser profile stays
  max_file_mb: 512    # the largest file a download or an upload may be
  profiles:
    web:
      egress: ["*"]   # any public host; an empty list reaches no website
      resolution: 1280x800
      limits: {memory_mb: 3072}
```

```sh
icaro bot create scout --profile claude --computer web
icaro bot edit billing --computer web    # --computer "" removes it
icaro bot computer show billing
icaro bot computer stop billing          # the browser profile stays
icaro bot computer reset billing --yes   # also wipes its cookies, storage and sign-ins
icaro bot computer tabs billing          # every thread's tabs
icaro bot computer log billing --limit 20   # the browser log's last lines; --thread ID for one thread
```

- **Network.** Each computer has its own internal network and egress proxy, and reaches nothing else: not its bot's agent container, other computers, previews, the daemon, loopback, the LAN or the cloud metadata address. The proxy allows the hosts in the profile's `egress` list on ports 443 and 80, or on the port an entry names. `*` allows any public host and is never implied. A LAN host needs its own `private:host[:port]` entry. A name that resolves to both public and blocked addresses is dialed only at its public ones.
- **Runtime.** A profile's `runtime` is used as set. Unset, it is Kata Containers where `/dev/kvm` and `kata-runtime check` work, else gVisor (`runsc`) where Docker has it, else, on macOS, plain `runc` inside Docker Desktop's VM. On any other host a computer does not start until its profile names a runtime; `runtime: runc` accepts the weaker boundary of a plain container.
- **Lifecycle.** A computer starts on first use and stops after `computers.idle_timeout` unused. At most `computers.max_active` run at once; a start over the cap waits up to a minute for one to stop, then fails. On its first start a computer pins the image `computers.image` resolves to, and keeps it until a reset. Pausing, archiving or deleting the bot, or changing its computer profile, stops its computer. After a daemon restart, a computer still running under its bot's current profile is kept; any other is stopped.
- **Files.** The browser profile, with the sites the bot is signed in to, is kept in `~/.icaro/bots/<id>/browser`. Two bots share no cookies or sign-ins. The agent's container and the computer share no directory: the daemon copies each finished download into the bot's `/workspace/downloads`, and stages each upload from `/workspace` into `~/.icaro/bots/<id>/uploads`, which the computer can read but not change. Either copy takes regular files only, never through a link, and at most `computers.max_file_mb` (512 MiB unless set) each.

The API is `GET /api/v1/bots/{name}/computer`, `/computer/tabs` and `/computer/log?limit=N&thread=ID` (`read` scope), and `POST /api/v1/bots/{name}/computer/stop` and `/computer/reset` (`write`). Listing the bots also returns the computer profiles they may name.

### Browser tools

A bot with a computer is served browser tools on its MCP server; a bot without one does not see them. The first call starts the computer.

| Tool | Does |
|---|---|
| `browser_tabs` | Lists the tabs of this conversation: id, title, origin and state (`open`, `closed` or `fenced`). |
| `browser_open {url}` | Opens a tab at an `http`, `https` or `about:blank` URL and waits for the page to settle. |
| `browser_navigate {tab, url \| back \| forward \| reload}` | Moves a tab. A closed or fenced tab reopens at the URL given or its last one. |
| `browser_snapshot {tab, image?}` | The page as text: one line per element, each with a reference such as `@3:0:51`, those in view first. With `image`, also a PNG of the viewport at most 1280 pixels wide. |
| `browser_screenshot {tab, ref?}` | A PNG of the viewport, or of one element. |
| `browser_wait {tab, text \| ref \| url, timeout?}` | Waits for text, an element or a URL: 10 seconds unless `timeout` says otherwise, at most 30. |
| `browser_close {tab}` | Closes a tab. |
| `browser_click {tab, ref, button?, count?}` | Clicks an element: left, right or middle, once, twice or three times. |
| `browser_hover {tab, ref}` | Moves the pointer over an element, as for a menu that opens on hover. |
| `browser_type {tab, ref, text, submit?}` | Replaces a field's text (empty text clears it); `submit` presses Enter after it. |
| `browser_select {tab, ref, option}` | Picks an option of a list box by its value or its label. |
| `browser_check {tab, ref, checked}` | Checks or unchecks a checkbox, radio button or switch; one already in that state is left alone. |
| `browser_press {tab, key}` | Presses a key in the focused element: Enter, Tab, Escape, Backspace, Delete, Space, the arrows, Home, End, PageUp, PageDown, or a chord such as `Control+A` or `Shift+Tab`. |
| `browser_scroll {tab, ref?, direction?}` | Scrolls an element into view, or the page or an element by most of the viewport. |
| `browser_dialog {tab, accept \| dismiss, text?}` | Answers the alert, confirm or prompt open on a tab. |
| `browser_steps {tab, steps}` | Runs up to 20 of the acting tools and `browser_wait` on one tab, in order, and returns each step's outcome and one snapshot. |
| `browser_upload {tab, ref?, paths}` | Gives up to 10 files from `/workspace` to a file input, or, with no `ref`, to the file chooser a click opened. |
| `browser_downloads` | Lists this conversation's downloads, newest first: name, state, size, and once saved, the path in `/workspace/downloads`. |
| `browser_handoff {tab, message}` | Asks a person to take over: brings the tab to the front and leaves a request with `message` (at most 500 characters, redacted). The bot then ends its turn. |

What they return:

- **Threads.** Each conversation (thread) sees and drives only its own tabs, and a page a tab opens joins that tab's thread.
- **References.** A reference is `revision:frame:node`. The revision moves when a tab loads a new document, so a reference from an older page fails as stale rather than reaching another element; a move within the page keeps it.
- **Snapshots.** At most 200 elements and 20,000 characters. A snapshot that repeats the last one is `(page unchanged)`. Password, one-time-code and card fields show no value. `challenge: needs-person` marks a CAPTCHA or similar, which the bot must not try to solve.
- **Untrusted.** Everything a page says reaches the agent inside the untrusted-data envelope, with the daemon's secret values and secret-looking URL parameters (`token`, `code`, `sig` and the like) redacted.
- **Fencing.** If the browser exits or contact with the computer is lost while an action is in flight, the action is reported as `uncertain` and its tab is **fenced**. A fenced tab takes no action until it is navigated, so nothing is repeated by accident.
- **Acting.** An action finds its element by reference, scrolls it into view, and needs it shown and enabled. A click, hover or check also needs the element on top at its centre: one under an overlay, a cookie banner or another frame fails as `covered` and is never clicked. The action then waits for the page to settle and reports its URL, whether a new page loaded, and any dialog it opened. While a dialog is open, the page does nothing else, so every action but `browser_dialog` is refused.
- **Typing.** `browser_type` refuses password, one-time-code and payment card fields: secrets reach a page only through a person, or `sign_in` once the vault serves it. `browser_press` takes letters and digits only in a chord with Control, Alt or Meta, and refuses paste.
- **Downloads.** An action that starts a download names it in `downloads_started`. The browser saves it under an id, never a name the page chose. Once it is complete, the daemon copies it to `/workspace/downloads` under the page's name, made safe and with secrets redacted, as `name (2).ext` when that is taken, and `browser_downloads` shows the path. A download over `computers.max_file_mb` is cancelled and listed as failed.
- **Uploads.** No file chooser opens on the computer's screen. A click that opens one reports `file_chooser`, as does the snapshot, and `browser_upload` without a `ref` answers it. A file input can also take files by its reference, even when the page hides it. More than one file needs an input that takes several. The page receives each file under its own name. The files of the last 8 uploads stay staged, since a page reads a file when its form is sent; a computer's start clears them.
- **Steps.** `browser_steps` stops at the first step that fails, and the steps after it do not run. Its references come from the snapshot taken before the call, so after a step loads a new page, later references fail as stale; a `wait` step can wait for the new page first. Each step is checked, refused and logged as the tool it names.
- **Holds.** While a person has control of the computer, every browser tool is refused with `person_has_control`.
- **Time.** A call ends after 60 seconds, a wait after its timeout plus 10.

Each call is one line in `~/.icaro/bots/<id>/browser.log`: the time, the delivery, the thread, the tool, the tab, the origin, the element acted on (its role and name) and the outcome, redacted as it is written; a step of `browser_steps` is a line of its own. Text typed is logged, cut at 200 characters, only once the field was found not to be secret; an upload logs the files it gave. Screenshots and snapshot images are not logged, only that one was taken. The bot's page shows the last 50 lines, and `icaro bot computer log` up to 500, oldest first, by thread with `--thread`.

### Handing over to a person

A CAPTCHA, a second factor or a choice only you can make stops a bot. It calls `browser_handoff`, says what it needs, and ends its turn. The delivery then **waits**, like an approval: nobody is answered and a workflow's `bot` step stays parked, with no time limit but the step's own.

The request shows on the bot's page in the web UI, under the message that asked and in the computer panel, with the bot's message; the [desktop app](desktop.md#notifications) notifies you of it. **Show the screen** opens the computer's screen, view-only. **Take control** there passes your keyboard and mouse on, and the bot's tools are refused while you hold it. Then:

- **Return** it with **Hand back**. The delivery is queued again, and the bot's next turn starts from a fixed message saying that you handed control back and that it should take a fresh snapshot. The references it held before are stale, since you may have changed the page.
- **Cancel** it with **Cancel request**. The delivery is cancelled with the reason `a person cancelled the handoff`, and whoever asked the bot is answered with that.

```sh
icaro bot computer takeover billing        # the request, or who has control
icaro bot computer return billing          # hand it back without driving
icaro bot computer cancel billing --yes    # cancel the delivery that asked
```

You can also take control when the bot did not ask, to look at a page with it or set something up: its browser tools wait until you hand the computer back or **End takeover**.

Only one window holds control at a time, and only one person: another person who asks is refused. Closing or losing the window, or `computers.handoff_timeout` (30 minutes by default) without input, ends your control without deciding, and the bot's request waits again. A daemon restart does the same. Cancelling the delivery another way (`icaro bot cancel`, the asking bot's `interrupt`, closing the thread, archiving the bot) ends the request; a workflow step's deadline ends it as `expired`. Each start and end of control is in the vault's audit trail as `desktop_control` and `desktop_control_end`.

The API is `GET /api/v1/bots/{name}/computer/takeover` (`read` scope) and, with `write` scope, `GET /api/v1/bots/{name}/computer/desktop?viewer=ID` (the viewer's WebSocket; opening it starts the computer), `POST /api/v1/bots/{name}/computer/takeover` with `{"viewer": ID}` to take control from that window, and `POST .../takeover/return` and `.../takeover/cancel`. `ID` is 16 to 64 letters, digits, `-` or `_`, drawn at random for each window.

## Logins

A bot uses the login of its profile: `icaro login PROFILE` signs it in, as for sessions. While the login runs, the profile's bots wait queued. With overlay homes (Linux), a running bot's home sits over the seed the login rewrites, so the login refuses to run while one does; stop the bot's session first (`icaro session stop ID`), or pass `--force`.

Agent CLIs refresh their tokens in the home they run in, so a bot's layer can keep a login that has diverged from the profile's. When the bot's login has expired, sign the profile in again, then reset the bot's own copy:

```sh
icaro login claude
icaro bot reset-login billing --yes
```

`reset-login` stops the bot's container and removes the files the agent keeps its login in from the bot's home, so its next start uses the profile's login. Its transcripts and workspace stay.

A home that is a copy (off Linux, with `sessions.home_mode: copy`, or after an overlay mount failed) does not see a new login of its profile at all. A layer keeps its form, so run `icaro bot reset-login` for each of the profile's bots after every `icaro login`.

## Doctor checks

`icaro doctor` reports three things about bots, each as a warning:

| Check | Reports | Fix |
|---|---|---|
| `bot profiles` | A bot whose profile is not in `bots.profiles`. Its session refuses to start, so its messages fail. | Move the bot to a listed profile with `icaro bot edit NAME --profile P`, list its profile, or archive it. |
| `bot logins` | A profile in `bots.profiles` that is not signed in and injects no key, or whose allowlist does not reach its provider. | `icaro login PROFILE`, or fix the profile's `egress`. |
| `bot homes` | A bot home that fell back to a copy where overlays are expected (Linux in `auto` mode, or `sessions.home_mode: overlay`). Where copies are the norm, the check names them without a warning. | After each `icaro login PROFILE`, run `icaro bot reset-login NAME --yes`, and fix overlay support so new bots get an overlay. |

Archived bots are left out. The checks that read bots are skipped while database migrations are pending.
