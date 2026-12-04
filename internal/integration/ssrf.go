package integration

import (
	"net"

	"icaro/internal/netguard"
)

// ErrBlockedAddress is returned when every address of a host is in a
// blocked range and the integration has no private-network opt-in.
var ErrBlockedAddress = netguard.ErrBlocked

// Resolver resolves host names; *net.Resolver satisfies it.
type Resolver = netguard.Resolver

// DialFunc dials a network address.
type DialFunc = netguard.DialFunc

// IsBlockedIP reports whether ip is in a range the executor refuses by
// default (03-security, "HTTP action executor"). The ranges are shared
// with the egress proxy in internal/netguard.
func IsBlockedIP(ip net.IP) bool { return netguard.IsBlocked(ip) }

// guardedDial resolves the host itself and dials only allowed addresses,
// so the check applies to the address actually connected to (no DNS
// rebinding between check and dial).
func guardedDial(resolver Resolver, dial DialFunc, allowPrivate bool) DialFunc {
	return netguard.Dial(resolver, dial, func(string) bool { return allowPrivate })
}
