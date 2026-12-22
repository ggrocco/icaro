# Web UI

The daemon serves a web UI at `/ui/`. It uses the same HTTP API as the CLI, so everything it shows comes from the same service layer.

## Opening it

```sh
icaro ui            # opens your browser
icaro ui --print    # prints the link instead
```

By default the daemon listens only on its Unix socket, which a browser cannot reach. `icaro ui` asks the daemon, over that socket, to open a **loopback-only** listener on `daemon.ui_listen` (default `127.0.0.1:8787`; the config rejects anything that is not a loopback address). It then prints a **sign-in link** that works once and expires after two minutes ([ADR 0023](../blueprint/docs/adr/0023-browser-access.md)):

```text
http://127.0.0.1:8787/ui/?token=icl_…
(single use, valid for 120s)
```

You can also paste an API token (`icaro token create --name me --scope write`) into the sign-in page.

When several people share the daemon, turn on [accounts mode](accounts.md) (`auth.mode: accounts`). Each person then signs in as their own user with a passkey, or with a one-time code plus an authenticator code, and pasting a token is refused. Admins get a **Users** page, and everyone gets an **Account** page for their own passkeys, authenticator and recovery codes.

### No sign-in on your own machine

On a single-user machine you can skip the sign-in entirely:

```yaml
# ~/.icaro/config/icaro.yaml
daemon:
  ui_trust_loopback: true
```

The UI listener then serves the browser as you, with no sign-in page, no **Sign out** and no session to expire, and `icaro ui` prints a plain `http://127.0.0.1:8787/ui/` link. A request must still name a loopback `Host` (so a DNS-rebinding page is refused), come from the same origin, and carry the CSRF header to change anything. The trust applies only to the `daemon.ui_listen` listener, never to `--listen`. Every process and every other OS user on the machine can then use the UI as you, so it is off by default ([ADR 0034](../blueprint/docs/adr/0034-remote-hosts-and-trusted-loopback.md)).

## Sessions and CSRF

Signing in exchanges the link or token for an `HttpOnly`, `SameSite=Strict` session cookie that lasts 12 hours. Every request that changes something, sign-in included, must also carry the `X-Icaro-CSRF: 1` header. A cross-site page cannot send that header without a CORS preflight, and the daemon answers none. The UI is served with a strict Content-Security-Policy (`frame-ancestors 'none'`, same-origin scripts and connections). **Sign out** deletes the session, and `icaro token revoke` ends every session signed in with that token. The token's scope applies: a `read` token can look but not change anything.

## What's in it

- **Workflows:** the workflows of this machine and of every signed-in host, fetched from all hosts at once. With more than one host, each row shows its reference (`alias:name`) and the host's label; a remote workflow opens in that host's own UI, and a host that cannot be reached is shown above the list without hiding the others (`icaro workflow list --all-hosts` from a terminal). Each local workflow has a graph of its DAG, the version history with diffs between versions, enable/disable, and **Run**. Run prompts for the `trigger.*` fields a manual run needs.
- **Editor:**
  - a form editor and a YAML editor over the same document, so fields the form doesn't know about, and comments, survive a round trip;
  - key completion from the JSON Schema;
  - the daemon's validation issues shown inline at their JSON Pointer;
  - a canonical JSON view;
  - a graph of the steps, drawn top to bottom, that stays in view while the form scrolls;
  - step cards that fold to one line (what the step runs and what it waits for, plus a count of its validation issues), with **Collapse all** and **Expand all**; clicking a step in the graph opens its card. Your browser remembers which steps of a saved workflow you collapsed, until you next open it (local storage, per browser);
  - saving only once the document validates.
  
  `uses:` steps get a typed form built from the action's inputs, approval and wait steps get their message and duration fields, bot steps get the bot's name, a thread key and the message, and integration triggers pick from the installed events.
- **Assistant:** the [workflow assistant](assistant.md)'s chats, and **Ask the assistant** in the editor: a chat docked beside the form that streams replies and the tools used, shows each proposal as a diff to accept or discard, and asks before any run. **New with assistant** on the workflows list starts one.
- **Bots:** your [bots](bots.md), with your messages that got no answer listed above them, and **New bot**. A bot's page has its controls (pause, resume, edit, reset login, archive, delete), its threads, the conversation of one thread with a box to send another message, and its inbox with **Cancel** and **Retry**. Messages from another bot or a workflow are marked as untrusted input. A bot with a computer also shows its screen on demand, with **Take control**, every thread's tabs and its browser log; a bot's request for a person shows as a card with **Hand back** and **Cancel request**. See [The Bots page](bots.md#the-bots-page).
- **Runs:** a run is drawn from the workflow version it ran with, so pending steps are visible. Status, attempts, outputs and live logs stream over SSE, with no polling. Until you pick a step, the first one that failed, waits or runs is shown, and each step lists how long it took. A [bot step](workflows.md#bot-steps) shows its bot, its delivery's id and status, and the thread to read. **Cancel** kills the step containers; **Re-run** starts the run again on the same workflow version, with the same trigger payload (`icaro runs rerun ID` from a terminal), and the new run links back to the one it repeats. A workflow that was deleted cannot be re-run. A run waiting on an [approval step](workflows.md#approvals-and-waits) shows its request with **Approve** and **Reject** (a rejection needs a comment); the decision records your token or session name as the approver.
- **Deliveries:** every inbound webhook with its verification result, the normalized payload, headers (secrets masked), the body, what each subscribed workflow did with it, and **Redeliver**.
- **Usage:** the `icaro usage` report for the profile homes over the last 1–90 days: totals, a per-day table, and every source and model with its confidence. Costs are labelled as estimates, unpriced usage shows `n/a` (and turns a total into "at least"), days over `usage.daily_limit_usd` raise an alert, and an unreadable source is shown instead of hidden. Your own `~/.claude` is read only by `icaro usage --host-claude`.
- **Hosts:** this machine and every remote Ícaro daemon the daemon is signed in to, any number at once. **Sign in to a host** takes an alias (the short name references use, as in `prod:deploy`), a label, the daemon's URL and an API token created there (`icaro token create --name me --scope read`). The daemon checks the token, seals it and sends it only to that URL; **Sign out** forgets it. Signing in needs an `admin` session. From a terminal: `icaro host login prod https://icaro.example.com --label Production`, `icaro host list`, `icaro host logout prod`.
- **Integrations:** the installed integrations, and a manifest editor that validates an edit and commits it to your `local` pack. An invalid edit is rejected before anything is written, and **Push** stays a manual button.
- **Vault:** the [vault](vault.md)'s entries with their kinds, URLs and field names (never values), and the audit trail, filtered by entry, session and action. Desktop rows link to the session's desktop.
- **Updates:** a banner above every page when a newer signed release is out: its version, a link to the release notes, **Install now** (or the package manager's command, for a Homebrew, deb or rpm install), and **Skip this version**. It also says when a staged install is waiting for a quiet moment, when an install was rolled back (with the daemon's log, `~/.icaro/logs/daemon.log`, to read), and when the daemon now runs a newer version than the page, with **Reload**. Installing and skipping need an `admin` session. When the install starts from this page, the new daemon opens the UI listener again, so the page reconnects without `icaro ui`. See [Upgrading](upgrading.md).
- **Settings:** the **Updates** section shows the update policy (`update.auto`), the channel, how this copy was installed, the last check and any error, a staged install and what it waits for, a skipped version with **Offer it again**, and the last install's outcome. **Check now** asks the release source at once. Settings are changed in the config file, not here.

  ![The update banner and the Updates section of Settings, offering v0.3.0 to a v0.2.0 daemon.](images/web-update.png)
- **Session desktop:** a [browser session](browser.md)'s screen, opened with `icaro session desktop ID` or from the Vault page. It is view-only until you choose **Take control**, which asks the daemon for the desktop's lease: one window at a time holds it, and only that window's keyboard and mouse reach the desktop. Opening it needs `write` scope; opens and leases are audited.

## Building it

Release binaries embed the UI. From source, run `make web` (needs Node 24) before `make build`; without it, `/ui/` explains how to build it. The end-to-end tests in `web/e2e/` drive the UI against a real daemon and Docker engine (`cd web && npx playwright test` after `make web build`).
