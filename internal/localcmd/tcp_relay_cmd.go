package localcmd

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/cli"
)

func init() { register("", newTCPRelayCmd) }

// newTCPRelayCmd is the internal command the daemon runs inside a session
// container to reach a loopback port (the desktop's VNC server, ADR 0047)
// over `docker exec`; users never call it directly.
func newTCPRelayCmd(*cli.Options) *cobra.Command {
	return &cobra.Command{
		Use:    "tcp-relay HOST:PORT",
		Short:  "Copy stdin and stdout to a loopback TCP port (internal)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return tcpRelay(cmd.Context(), args[0], cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
}

// tcpRelay copies in to the TCP port at addr and the port's replies to
// out, until the port closes. The end of in half-closes the connection.
// Only loopback addresses are accepted: the relay must not become a way
// out of the session's network.
func tcpRelay(ctx context.Context, addr string, in io.Reader, out io.Writer) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("tcp-relay: %s is not a loopback address", host)
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	go func() {
		_, _ = io.Copy(conn, in)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	_, err = io.Copy(out, conn)
	return err
}
