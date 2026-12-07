package localcmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"icaro/internal/api"
	"icaro/internal/cli"
	"icaro/internal/daemon"
	"icaro/internal/mcp"
	"icaro/internal/memory"
)

func init() { register("", newMCPCmd) }

// ContainerMCPSocket is where a session's memory socket is mounted inside
// its agent container (session.MemoryAttacher).
const ContainerMCPSocket = "/icaro/mcp.sock"

func newMCPCmd(opts *cli.Options) *cobra.Command {
	var socket, project, agent, relayURL, tokenFile string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run the stdio MCP bridge to Ícaro (for Claude Code, Codex and other MCP clients)",
		Long: "Bridges an MCP client speaking stdio to Ícaro's MCP server.\n\n" +
			"On the host (no --socket) it connects to the daemon's /mcp endpoint, scoped to the project of --project\n" +
			"(default: the current directory's git repository). Inside a session container the agent config runs\n" +
			"`icaro mcp --socket " + ContainerMCPSocket + "`, whose scope is fixed by the session. In a microVM session\n" +
			"(ADR 0048), where a socket cannot cross into the VM, it runs `icaro mcp --url <relay>/mcp/ --token-file\n" +
			"/icaro/mcp.token` instead: the same server, reached through the egress proxy with the session's token.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if relayURL != "" {
				b, err := relayBridge(relayURL, tokenFile)
				if err != nil {
					return err
				}
				turnHeader(b.Header)
				return runBridge(ctx, b)
			}
			if socket != "" {
				if _, err := os.Stat(socket); err != nil {
					return fmt.Errorf("mcp socket: %w", err)
				}
				b := &mcp.Bridge{Client: unixClient(socket), URL: "http://icaro/mcp", Header: http.Header{}}
				turnHeader(b.Header)
				return runBridge(ctx, b)
			}
			header := http.Header{}
			if project != "" || isRepo(".") {
				pid, err := memory.ProjectIDForPath(orDot(project))
				if err != nil {
					return err
				}
				header.Set(api.HeaderProject, pid)
				header.Set(api.HeaderBranch, memory.GitBranch(orDot(project)))
			}
			if agent != "" {
				header.Set(api.HeaderAgent, agent)
			}
			cfg, err := opts.ClientConfig()
			if err != nil {
				return err
			}
			if cfg.Remote() {
				header.Set("Authorization", "Bearer "+cfg.Daemon.Token)
				return runBridge(ctx, &mcp.Bridge{Client: &http.Client{}, URL: cfg.Daemon.URL + "/mcp", Header: header})
			}
			l := cfg.Layout()
			if err := daemon.EnsureRunning(ctx, l, opts.DaemonArgs()); err != nil {
				return fmt.Errorf("reach daemon: %w", err)
			}
			return runBridge(ctx, &mcp.Bridge{Client: daemon.HTTPClient(l, 0), URL: daemon.SocketBaseURL + "/mcp", Header: header})
		},
	}
	cmd.Flags().StringVar(&socket, "socket", "", "session MCP socket (inside agent containers: "+ContainerMCPSocket+")")
	cmd.Flags().StringVar(&relayURL, "url", "", "session MCP endpoint on the egress relay (microVM sessions)")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "file holding the session token for --url")
	cmd.MarkFlagsMutuallyExclusive("url", "socket")
	cmd.MarkFlagsRequiredTogether("url", "token-file")
	cmd.Flags().StringVar(&project, "project", "", "project directory that scopes memory (default: current git repository)")
	cmd.Flags().StringVar(&agent, "agent", os.Getenv("ICARO_AGENT"), "agent name recorded on memories")
	return cmd
}

// relayBridge is the bridge of a microVM session: it posts to url with the
// token read from file (never from argv or the environment). The relay
// is plain HTTP on the session's internal network, so the bridge goes
// direct, not through the forward proxy.
func relayBridge(url, file string) (*mcp.Bridge, error) {
	raw, err := os.ReadFile(file) //nolint:gosec // the session's own token file
	if err != nil {
		return nil, fmt.Errorf("mcp token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, fmt.Errorf("mcp token: %s is empty", file)
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	return &mcp.Bridge{Client: &http.Client{Transport: &http.Transport{Proxy: nil}}, URL: url, Header: h}, nil
}

// turnRe is the shape of a turn id.
var turnRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// turnHeader sets mcp.HeaderTurn on h to the bot turn this bridge runs
// under, when it runs under one: ICARO_TURN, or, when the agent CLI did
// not pass its environment on to its MCP servers, that of the nearest
// ancestor process that has it. It names the turn and nothing more: the
// daemon checks it against the bot's running turns.
func turnHeader(h http.Header) {
	t := os.Getenv(mcp.TurnEnv)
	if t == "" {
		t = ancestorEnv(host.proc, os.Getppid(), mcp.TurnEnv)
	}
	if turnRe.MatchString(t) {
		h.Set(mcp.HeaderTurn, t)
	}
}

// ancestorEnv returns key from the environment of process pid or, failing
// that, of its nearest ancestor that has it, reading the process
// filesystem at proc (Linux). It gives up after 32 generations, at pid 1,
// and at anything it cannot read.
func ancestorEnv(proc string, pid int, key string) string {
	for range 32 {
		if pid <= 1 {
			return ""
		}
		dir := filepath.Join(proc, strconv.Itoa(pid))
		if env, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil { //nolint:gosec // the process filesystem
			for _, kv := range strings.Split(string(env), "\x00") {
				if v, ok := strings.CutPrefix(kv, key+"="); ok {
					return v
				}
			}
		}
		stat, err := os.ReadFile(filepath.Join(dir, "stat")) //nolint:gosec // the process filesystem
		if err != nil {
			return ""
		}
		// pid (comm) state ppid ...; comm may hold spaces and parentheses.
		i := strings.LastIndexByte(string(stat), ')')
		fields := strings.Fields(string(stat)[i+1:])
		if i < 0 || len(fields) < 2 {
			return ""
		}
		if pid, err = strconv.Atoi(fields[1]); err != nil {
			return ""
		}
	}
	return ""
}

// runBridge serves stdin/stdout; stdout carries only JSON-RPC.
func runBridge(ctx context.Context, b *mcp.Bridge) error {
	err := b.Run(ctx, os.Stdin, os.Stdout)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func unixClient(sock string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
}

func isRepo(dir string) bool {
	root, err := memory.ProjectRoot(dir)
	if err != nil {
		return false
	}
	// ProjectRoot resolves symlinks (macOS temp dirs live under one), so
	// compare against the resolved path.
	abs, _ := filepath.Abs(dir)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return root != abs || fileExists(filepath.Join(abs, ".git"))
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func orDot(p string) string {
	if p == "" {
		return "."
	}
	return p
}
