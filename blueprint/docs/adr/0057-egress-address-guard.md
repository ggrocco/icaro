# ADR 0057 — The egress proxy checks the addresses an allowed host resolves to

**Status:** Accepted. Amended by [ADR 0058](0058-egress-allowlist-ports.md): entries name their ports, and an entry without one allows only 443 for CONNECT and 80 for plain HTTP.
- Amends [ADR 0005](0005-persistent-home-egress.md) and [ADR 0012](0012-egress-proxy-and-home-layers.md): the egress allowlist now limits addresses as well as names.
- Amends [ADR 0043](0043-import-boundaries-depguard.md): one foundation package may import another (below).
- Shares the integration executor's SSRF guard of [ADR 0016](0016-pack-loading-action-execution.md).

## Context

A profile's egress proxy (ADR 0012) allows a connection when the **host name** matches the profile's allowlist: an exact name or `*.domain`. It then dialed that name with a plain `net.Dialer`, without looking at the address the name resolved to.

So an allow-listed name was a path to any address that name could resolve to. Three ways:
- **A wildcard entry** (`*.example.com`) covers names anyone who controls that domain can point at any address.
- **A name that resolves to an internal address,** by misconfiguration or on purpose.
- **DNS rebinding.** A name that answers with a public address when it is checked and a private one when it is dialed.

Through any of these, a prompt-injected agent could reach:
- the cloud metadata service (`169.254.169.254`), which hands out instance credentials on cloud VMs;
- the Docker bridge gateway, and services on the host;
- the user's LAN.

All of this works on any port, because CONNECT takes whatever port the client names.

The integration action executor already had the right guard (ADR 0016, `internal/integration/ssrf.go`). It resolves the name itself, drops addresses in blocked ranges, and dials the address it checked, so there is no rebinding window. Its ranges cover:
- loopback, private, link-local and metadata, CGNAT, documentation, multicast and reserved;
- NAT64, IPv4-compatible and IPv4-translated forms of those;
- 6to4 addresses that embed a blocked IPv4 address, Teredo, and ULA.

The proxy could not use it: depguard keeps the egress proxy a foundation package that imports no other icaro package (ADR 0043), and keeps `internal/integration` from importing anything under `internal/container`.

## Decision

**One guard, in its own package.**
- The blocked ranges and the guarded dial move to `internal/netguard`. It imports only the standard library, so it is a foundation package.
- `internal/integration` keeps its names (`IsBlockedIP`, `ErrBlockedAddress`, `guardedDial`) as thin wrappers over it, so the executor's behaviour is unchanged.

**The egress proxy dials only checked addresses.**
- For every upstream connection, CONNECT or plain HTTP, the proxy first checks the name against the allowlist, as before. It then resolves the name itself and skips every address in a blocked range, and connects to the first remaining address that answers.
- **Mixed answers.** A name with both public and blocked answers is dialed only at its public addresses, as the executor does. That is as safe as refusing the name, and it keeps hosts working whose DNS also publishes an internal address.
- **No path around the guard.** The proxy's `Dial` hook now receives only addresses the guard has checked, so nothing can dial a name directly.

**Private destinations are an explicit opt-in.**
- An allowlist entry written `private:<host>` (or `private:*.domain`) may resolve to blocked addresses: a registry on the LAN, a service on the host such as `host.docker.internal`, or an IP literal such as `private:10.0.0.5`.
- The prefix is accepted in `profiles.<name>.egress`, and nowhere else. Nothing in a workflow file can add one, because the allowlist is operator configuration.

**A refusal says why and how to fix it.**
- A host refused by the guard gets a 403: "<host> resolves only to private, loopback, link-local or reserved addresses; to allow it, list it as private:<host> in this profile's egress allowlist".
- The proxy logs it as `egress denied` with `reason="private address"`. A name that does not match the allowlist is logged with `reason="not allow-listed"`.
- A name that does not resolve stays a 502.

**Doctor warns before sessions fail.** A new check, `egress private hosts`, resolves each non-wildcard, non-`private:` entry from the daemon's machine. It warns about every entry whose addresses are all blocked, naming the `private:` fix. It runs under one 5-second budget, so a slow resolver cannot stall `icaro doctor`. The proxy itself resolves again on every connection, so the check is advice, not the boundary.

**Import rule.**
- `internal/netguard` joins the foundation packages.
- The egress proxy leaves the foundation rule and gets its own strict rule (`egress-proxy` in `.golangci.yml`): the standard library and `internal/netguard`, nothing else. That is narrower than before, since a foundation package could also import any third-party module.

**Not in this change: a port policy.** CONNECT still takes any port on an allowed, checked address. Limiting ports to 443 and 80 unless an entry names a port would break profiles that reach registries or services on other ports today, so it needs its own migration path. It is left to a follow-up. The per-bot computers of [ADR 0053](0053-computers.md) already specify it for their own proxies, and they depend on this guard. *[ADR 0058](0058-egress-allowlist-ports.md) adds it.*

## Consequences

- **Closed paths.** An allow-listed name can no longer reach cloud metadata, the host, the Docker bridge or the LAN, whatever it resolves to, unless the operator wrote `private:` for it. DNS rebinding cannot move a connection after the check.
- **Possible breakage on upgrade.** Profiles that intentionally reach private services through a plain entry break until the entry gets the `private:` prefix. The proxy's 403 and `icaro doctor` name the fix.
- **One definition of "blocked".** The executor and the proxy share one definition of blocked ranges, so a change to them applies to both, and its tests live in `internal/netguard`.
- **New files and changes:**
  - `internal/netguard`;
  - the `private:` prefix in egress allowlists and its validation;
  - the doctor check;
  - the `egress-proxy` depguard rule;
  - `internal/netguard/` in CODEOWNERS, beside the proxy and the executor.
