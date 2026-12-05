// Package localcmd holds the commands that run without a daemon or act on
// this machine, so they cannot be thin API clients: the daemon itself
// (serve), the processes it starts (egress-proxy, mcp), offline set-up and
// diagnosis (init, migrate, token, setup, doctor), the binary's own
// lifecycle (update, service), exec into session containers, and offline
// tools (schemas, validation, packs, preview lint, usage, models, skill).
// They join internal/cli's tree through cli.Main (ADR 0043).
package localcmd

import (
	"github.com/spf13/cobra"

	"icaro/internal/cli"
)

var commands []cli.Command

// register adds a command under the root (parent "") or an existing group.
func register(parent string, f func(*cli.Options) *cobra.Command) {
	commands = append(commands, cli.Command{Parent: parent, New: f})
}

// registerHost adds a command that needs the daemon's own machine (see
// cli.Command.HostOnly).
func registerHost(parent string, f func(*cli.Options) *cobra.Command) {
	commands = append(commands, cli.Command{Parent: parent, New: f, HostOnly: true})
}

// Commands returns the commands to add to the CLI tree.
func Commands() []cli.Command { return append([]cli.Command(nil), commands...) }
