package doctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"icaro/internal/paths"
)

// daemonIDs is the daemon's uid and gid; ownerOf is a file's owner, false
// where the platform does not say. Tests replace both.
var (
	daemonIDs = osIDs
	ownerOf   = osOwner
)

func osIDs() (int, int) { return os.Getuid(), os.Getgid() }

// HomeOwnersCheck finds session and bot home layers (the upper layer of an
// overlay home) that belong to another uid than the daemon's. Before home
// volumes were mounted with nocopy, Docker filled an empty one with the
// agent image's /home/icaro and gave its root that directory's owner
// (uid 1000): on a host whose uid is not 1000, the agent could not write
// its home, and removing the session failed. Only root can give the
// layers back, so the check prints the command instead of fixing them.
func HomeOwnersCheck(l paths.Layout) Check {
	return Check{Name: "home layer owners", Run: func(context.Context) Result {
		uid, gid := daemonIDs()
		if uid == 0 {
			// A root daemon hands layers to the session user itself.
			return Result{Severity: OK, Detail: "the daemon runs as root"}
		}
		var layers []string
		for _, pattern := range []string{
			filepath.Join(l.Homes(), "*", "sessions", "*", "upper"),
			filepath.Join(l.Bots(), "*", "home", "upper"),
		} {
			m, _ := filepath.Glob(pattern) // the patterns are well formed
			layers = append(layers, m...)
		}
		var bad []string
		others := map[int]bool{}
		for _, p := range layers {
			fi, err := os.Lstat(p)
			if err != nil {
				continue
			}
			if owner, ok := ownerOf(fi, p); ok && owner != uid {
				bad = append(bad, p)
				others[owner] = true
			}
		}
		if len(bad) == 0 {
			return Result{Severity: OK, Detail: fmt.Sprintf("every home layer belongs to uid %d", uid)}
		}
		sort.Strings(bad)
		var owners []string
		for o := range others {
			owners = append(owners, fmt.Sprintf("uid %d", o))
		}
		sort.Strings(owners)
		return Result{Severity: Error, Detail: fmt.Sprintf(
			"%d home layer(s) belong to %s, not to the daemon's uid %d: their agents cannot write their home, and removing their session fails. Give them back with: sudo chown -R %d:%d %s",
			len(bad), strings.Join(owners, ", "), uid, uid, gid, strings.Join(bad, " "))}
	}}
}
