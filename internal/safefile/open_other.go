//go:build !unix

package safefile

import "os"

// openFlags: there are no FIFOs to guard against off Unix, and the daemon
// does not run there (ADR 0039).
const openFlags = os.O_RDONLY
