# Vault

The vault holds the logins, tokens and notes that agents need for work in a browser or against an API: a test account's username and password, a service token, a recovery note. It lives inside the Ícaro daemon, sealed with the same master key as [workflow secrets](workflows.md#secrets), and **every access is written to an audit trail** before a value is returned ([ADR 0049](../blueprint/docs/adr/0049-vault.md)).

Vault entries are separate from workflow secrets and integration credentials. Those are never returned to anything. A vault entry is meant to be read by an agent, but only by sessions you granted it to, and each read is recorded.

## Add an entry

```sh
# A login: the username is a plain field, the password is read from a hidden prompt.
icaro vault set github-bot --kind login --url https://github.com/login --field username=bot

# A token, from stdin (never from argv, so it stays out of your shell history).
printf %s "$STRIPE_TEST_KEY" | icaro vault set stripe-test --kind token --url https://dashboard.stripe.com

icaro vault ls
```

`--field NAME=VALUE` sets fields that are not secret, such as `username`. Secret fields are read from stdin or a hidden prompt: `password` for a login, `token` for a token, `notes` for a note, or the names you list with `--secret`. Running `set` again replaces the entry. `icaro vault rm NAME --yes` deletes it.

## Grant it

A new entry can be read by nobody. Grant it to the sessions of a profile, and optionally to one project only:

```sh
icaro vault grant github-bot --profile browser
icaro vault grant stripe-test --profile browser --project ~/src/shop
icaro vault revoke stripe-test --profile browser --project ~/src/shop
```

A session can read an entry when it is running, its profile has a grant, and the grant has no project or names the session's project. Workflow `agent` steps run as sessions of their profile, so the same grants apply to them. Assistant sessions never see the vault. `icaro doctor` warns about entries that nobody can read.

## How agents use it

Sessions get two MCP tools beside the [memory tools](memory.md):

- `vault_list` returns the entries this session may read: name, kind, URL and field names, with no values.
- `vault_get {name, field}` returns one field's value.

A session of a profile with a [desktop](browser.md) also gets a preamble that tells the agent to look up logins with these tools, to type a secret only into the site it belongs to, and never to print, log or commit it. Every value that `vault_get` returns is added to the session's log redactor, so it shows as `***` in step logs and captured outputs.

## Read the audit trail

```sh
icaro vault audit                            # newest first
icaro vault audit --entry github-bot --since 24h
icaro vault audit --action denied
icaro vault audit --session 01J… --json
```

Each row records when, the action, the entry and field, who (a session, or the API token or UI user), the session's profile and project, and the outcome. The actions are:

| Action | Recorded when |
| --- | --- |
| `get` | a session read a field |
| `list` | a session listed its entries |
| `denied` | a read was refused: no grant, another project, a stopped session, an unknown entry or field |
| `set`, `delete`, `grant`, `revoke` | someone changed the vault |
| `desktop_open`, `desktop_close` | someone opened or closed a session's [desktop](browser.md#watch-and-take-control), or a bot's computer |
| `desktop_control`, `desktop_control_end` | someone took control of a desktop, and how it ended: returned, cancelled or expired |

The write to the audit trail comes first. If it fails, the agent gets an error and no value. The **Vault** page of the [web UI](ui.md) shows the entries, with no values, and a filterable audit table. Audit rows are kept forever unless you set a retention:

```yaml
vault:
  audit_retention: 2160h   # 90 days; pruned hourly
```

## What it does not protect against

- **An agent that reads a password can leak it.** The audit trail tells you which session read what, but it cannot stop that session from sending the value to a host its profile's [egress allowlist](sessions.md#egress-allowlist) allows. Grant entries narrowly, prefer test accounts and scoped tokens, and keep the allowlists of profiles with vault grants short.
- **Values are redacted in Ícaro's logs, not everywhere.** A value the agent types into a page, or writes into a file in its worktree, is outside the redactor's reach.
- **There is no per-read approval yet.** A granted session can read the entry whenever it runs. Revoke grants you no longer need.
