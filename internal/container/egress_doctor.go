package container

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/netguard"
)

// NetworkEngine is what the egress network check needs (docker.Engine).
type NetworkEngine interface {
	Ping(ctx context.Context) error
	ListNetworks(ctx context.Context, prefix string) ([]docker.NetworkInfo, error)
	RemoveNetwork(ctx context.Context, name string) error
}

// EgressNetworkCheck reports every egress network (icaro-egress-*) that is
// not internal: a session container on it would reach the internet
// directly instead of through the egress proxy (ADR 0005). Sessions
// refuse to start on such a network; the fix removes the unused ones so
// the next session recreates them internal.
func EgressNetworkCheck(e NetworkEngine) doctor.Check {
	return doctor.Func("egress networks", func(ctx context.Context) doctor.Result {
		if err := e.Ping(ctx); err != nil {
			return doctor.Result{Severity: doctor.Skipped, Detail: "docker unreachable"}
		}
		nets, err := e.ListNetworks(ctx, NetworkName(""))
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
		}
		var bad, inUse, unused []string
		for _, n := range nets {
			if n.Internal {
				continue
			}
			bad = append(bad, n.Name)
			if n.Containers > 0 {
				inUse = append(inUse, fmt.Sprintf("%s (%d container(s))", n.Name, n.Containers))
			} else {
				unused = append(unused, n.Name)
			}
		}
		if len(bad) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf("%d egress network(s), all internal", len(nets))}
		}
		res := doctor.Result{Severity: doctor.Error, Detail: "not internal, so containers bypass the egress proxy: " + strings.Join(bad, ", ")}
		if len(inUse) > 0 {
			res.Detail += "; stop the sessions on " + strings.Join(inUse, ", ") + " and run `docker network rm` on them"
		}
		if len(unused) > 0 {
			res.Fix = func(ctx context.Context) (string, error) {
				for _, n := range unused {
					if err := e.RemoveNetwork(ctx, n); err != nil {
						return "", err
					}
				}
				return "removed " + strings.Join(unused, ", ") + "; the next session recreates them internal", nil
			}
		}
		return res
	})
}

// privateLookupBudget bounds all the name lookups of one run of
// EgressPrivateHostsCheck, so a slow resolver cannot stall doctor.
const privateLookupBudget = 5 * time.Second

// EgressPrivateHostsCheck reports allow-listed egress hosts that resolve,
// from this machine, only to private, loopback, link-local or reserved
// addresses. The egress proxy refuses them (ADR 0057) unless the entry is
// written private:<entry>, so a session that needs one fails with a 403.
// Wildcard entries cannot be resolved and hosts that do not resolve are
// not reported; the proxy resolves again on every connection. Entries
// that do not parse are left to config validation.
func EgressPrivateHostsCheck(profiles map[string][]string, res netguard.Resolver) doctor.Check {
	return doctor.Func("egress private hosts", func(ctx context.Context) doctor.Result {
		ctx, cancel := context.WithTimeout(ctx, privateLookupBudget)
		defer cancel()
		names := make([]string, 0, len(profiles))
		for name := range profiles {
			names = append(names, name)
		}
		sort.Strings(names)
		var found []string
		for _, name := range names {
			for _, entry := range profiles[name] {
				rule, err := netguard.ParseRule(entry)
				if err != nil || rule.Private || rule.Wildcard() {
					continue
				}
				if onlyBlocked(ctx, res, rule.Host) {
					found = append(found, name+": "+entry)
				}
			}
		}
		if len(found) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no allow-listed host resolves only to private addresses"}
		}
		return doctor.Result{Severity: doctor.Warning, Detail: "the egress proxy refuses these hosts because they resolve only to private, loopback, link-local or reserved addresses: " +
			strings.Join(found, ", ") + "; if that is intended (a registry on your network), write the entry as " + netguard.PrivatePrefix + "<entry> in the profile's egress list"}
	})
}

// onlyBlocked reports whether host resolves, and every address it
// resolves to is in a blocked range.
func onlyBlocked(ctx context.Context, res netguard.Resolver, host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return netguard.IsBlocked(ip)
	}
	addrs, err := res.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		if !netguard.IsBlocked(a.IP) {
			return false
		}
	}
	return true
}
