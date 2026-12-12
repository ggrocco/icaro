package localcmd

import (
	"github.com/spf13/cobra"

	"icaro/internal/cli"
	computerhost "icaro/internal/computer/host"
)

func init() {
	register("", newComputerHostCmd)
	register("", newComputerBridgeCmd)
}

// newComputerHostCmd is the supervisor a computer container runs under
// tini (ADR 0053); users never call it directly.
func newComputerHostCmd(*cli.Options) *cobra.Command {
	var c computerhost.Config
	cmd := &cobra.Command{
		Use:    "computer-host",
		Short:  "Run a computer's display, VNC server and browser (internal)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return computerhost.New(c, cmd.ErrOrStderr()).Run(cmd.Context())
		},
	}
	f := cmd.Flags()
	f.StringVar(&c.Resolution, "resolution", "1920x1080", "screen size, WIDTHxHEIGHT")
	f.StringVar(&c.Proxy, "proxy", "", "the computer's egress proxy, host:port (required)")
	f.StringVar(&c.Profile, "profile", computerhost.ProfileDir, "the browser's profile directory")
	f.StringVar(&c.Downloads, "downloads", computerhost.DownloadsDir, "the downloads directory")
	f.StringVar(&c.Socket, "socket", computerhost.Socket, "the socket the bridge connects to")
	f.BoolVar(&c.MicroVM, "microvm", false, "the computer runs in a microVM (ADR 0048)")
	return cmd
}

// newComputerBridgeCmd joins its stdio to the supervisor's socket: the
// daemon runs it with `docker exec -i` to speak CDP to the browser.
func newComputerBridgeCmd(*cli.Options) *cobra.Command {
	var socket string
	cmd := &cobra.Command{
		Use:    "computer-bridge",
		Short:  "Copy stdin and stdout to a computer's supervisor (internal)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return computerhost.Bridge(cmd.Context(), socket, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&socket, "socket", computerhost.Socket, "the supervisor's socket")
	return cmd
}
