# ADR 0058 — Egress allowlist entries name their ports

**Status:** Accepted.
- Amends [ADR 0057](0057-egress-address-guard.md): adds the port policy it left to a follow-up, with the migration path it asked for.
- Amends [ADR 0012](0012-egress-proxy-and-home-layers.md): an allowlist entry is `[private:]host[:port]`, and the proxy matches the port as well as the name.
- Uses the port rule [ADR 0053](0053-computers.md) gives computer proxies, so both kinds of proxy read entries the same way.

## Context

ADR 0057 makes the egress proxy dial only addresses it has checked. It left ports open. CONNECT took whatever port the client named, and plain HTTP went to whatever port the URL named. So an allowed name reached every service on its host, not only the one the profile needed:
- SSH on 22, a database, an admin console, an SMTP relay, on any allowed public host;
- for a `private:` entry, every port of that LAN host. `private:host.docker.internal` opened every service on the user's machine, where the user meant one.

Agents need few ports. Provider APIs, package registries and git over HTTPS use 443, and a few mirrors use plain HTTP on 80. A registry or service on another port is the exception, and it is the operator's to name.

The allowlist also had no single reader, so three places disagreed about what an entry means:
- **Config validation** refused any entry with a `:`. So `private:registry.lan:5000`, the form ADR 0053 writes, could not be written, and neither could an IPv6 address.
- **The proxy** compared names with its own matcher.
- **Doctor's provider check** (`workflow assistant`, `agent steps`) compared strings exactly. It reported `private:api.anthropic.com` and `*.anthropic.com` as not reaching the provider, though the proxy allows both.

## Decision

**One entry grammar, one parser.** An entry is `[private:]host[:port]`:
- `host` is a DNS name (labels of letters, digits, `-` and `_`), `*.domain` (any name under `domain`), or an IP address. An IPv6 address is written in brackets: `[fd00::1]`, `[fd00::1]:5000`.
- `port` is a decimal port, 1–65535.
- Letter case, surrounding space and a trailing dot do not matter. A wildcard never matches an IP address.
- A bare `*` is refused. ADR 0053 reserves it, for computer profiles only.

`netguard.ParseRule` is the only parser. Config validation, the proxy and doctor all use it. `icaro egress-proxy --allow` refuses to start on an entry it cannot parse, instead of ignoring it.

**Ports.**
- An entry without a port allows **443 for CONNECT** and **80 for plain HTTP** (an absolute-URI request).
- `host:port` allows that one port, for either kind of request. A host needs one entry per port.
- `private:` belongs to its entry: `private:registry.lan:5000` lets port 5000 reach a private address, not 443. When a private and a plain entry both match a host and port, the private one applies, as in ADR 0057.
- The proxy checks the port with the name, before it resolves anything. The upstream dial checks again, so the plain-HTTP transport cannot dial anything the handler refused.

**A refusal names the entry to add.**
- A listed host on an unlisted port gets a 403: "port P of HOST is not in this profile's egress allowlist; an entry without a port allows only 443 for CONNECT and 80 for plain HTTP, so list HOST:P to allow it". The suggestion carries `private:` when the host's entry has it. The proxy logs `egress denied` with the port and `reason="port not listed"`.
- A host refused by the address guard gets ADR 0057's 403. It now suggests the entry with the port that matched, such as `private:registry.lan:5000`.
- A host that is not listed at all is refused as before. Its log line now carries the port too.

**Doctor reads entries the way the proxy does.**
- `egress private hosts` (ADR 0057) parses each entry and resolves its host, so `registry.lan:5000` and `[fd00::1]` are checked. It suggests `private:<entry>`.
- The provider check of the workflow assistant and of agent steps asks whether the allowlist allows the provider's host on CONNECT to 443. `*.anthropic.com`, `private:api.anthropic.com` and `api.anthropic.com:443` reach the provider; `api.anthropic.com:8443` does not.

**Fuzzing.** The grammar reads operator configuration, and the matcher reads the host and port the agent asks for. `FuzzParseRule` in `internal/netguard` covers both and joins the CI fuzz matrix.

**Migration.** ADR 0057 deferred the port policy until it had a migration path. This is that path:
- **The built-in profiles do not change.** Their entries are HTTPS hosts. So does every entry that is only used for HTTPS on 443 or plain HTTP on 80, which is what agent CLIs, package managers and git over HTTPS use.
- **A profile that reaches another port** fails, on upgrade, on its first connection to that port. The 403 gives the exact entry to add. The proxy's log has the host and port. Doctor cannot find these profiles ahead of time, because the allowlist never recorded ports.
- **Every proxy takes the new rule at once.** A new helper image changes each proxy's hash label (ADR 0012), so no old proxy keeps running with the old rule.
- **Some entries the old validator accepted are now refused,** and config validation names each one. They are a bare `*`, names with characters DNS does not allow, empty labels and labels over 63 characters. The old matcher compared such entries as literal text, so none of them ever matched a real host, and no working access is lost.
- **A client that tunnels plain HTTP through CONNECT** (some HTTP libraries do) needs a `host:80` entry.

## Alternatives considered

- **Leave ports open.**
  - Gains: nothing breaks.
  - Against: an allowed name, and above all a `private:` entry, reaches every service on its host.
- **An any-port entry, `host:*`.**
  - Gains: a one-line migration for any profile.
  - Against: it brings back the old reach in a form that is easy to copy from one profile to the next. A profile needs few ports, and listing them is short. A range or wildcard can be added later if real profiles need one.
- **Allow 80 for CONNECT too.**
  - Gains: clients that tunnel plain HTTP keep working without an entry.
  - Against: CONNECT is the TLS path, and ADR 0053 gives it 443 only. A tunnel to 80 is rare, and `host:80` covers it.
- **Keep three readers and fix each one.**
  - Gains: smaller change.
  - Against: they drifted once already. One parser, fuzzed once, cannot drift.

## Consequences

- **Narrower reach.** An allowed name reaches HTTPS and plain HTTP on that host and nothing else, unless an entry names the port. A `private:` entry reaches one service, not the whole host.
- **Possible breakage on upgrade.** A profile that reaches a non-standard port breaks until its entry names the port. The 403 and the proxy log name the fix.
- **One grammar.** Config validation, the proxy and doctor read entries the same way. IPv6 addresses and `host:port` can now be written. The per-bot proxies of ADR 0053 can reuse the grammar.
- **New code:**
  - `netguard.Rule`, `ParseRule` and `Allowlist`, and `FuzzParseRule`;
  - `egressproxy.New` now returns an error for an invalid entry.
