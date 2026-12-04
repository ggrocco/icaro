// Package cli wires the icaro command tree. Its commands are thin clients
// of the daemon (ADR 0001): they reach it through internal/apiclient and
// link no domain package (ADR 0043). Commands that run without a daemon or
// act on this machine (serve, setup, doctor, offline tools) live in
// internal/localcmd and join the tree through Main's extra commands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
	"icaro/internal/config"
	"icaro/internal/daemon"
	"icaro/internal/platform"
)

// version is set at build time via -ldflags.
var version = "dev"

// Version returns the build version.
func Version() string { return version }

// Options are the global flags every command shares.
type Options struct {
	configPath string
	home       string
}

// Command adds a command defined outside this package to the tree: under
// the root, or under the existing group named Parent (e.g. "preview").
type Command struct {
	Parent string
	New    func(*Options) *cobra.Command
	// HostOnly marks a command that acts on the daemon's own machine: it
	// runs the daemon, opens its database, or execs into its containers
	// through the local Docker engine. Where no daemon can run it is
	// refused; every other command goes through the API and works against
	// a remote daemon.
	HostOnly bool
}

// hostOnlyKey is the annotation that marks a host-only command.
const hostOnlyKey = "icaro/host-only"

// HostOnly reports whether cmd, or a group it belongs to, is host-only.
func HostOnly(cmd *cobra.Command) bool { return hostOnlyCmd(cmd) != nil }

// hostOnlyCmd returns the host-only command cmd is or belongs to, or nil.
func hostOnlyCmd(cmd *cobra.Command) *cobra.Command {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[hostOnlyKey] == "true" {
			return c
		}
	}
	return nil
}

// ExitError carries a specific process exit code (e.g. an agent's).
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// commandFactories lets each command file register itself from init(), so
// adding a command never needs an edit here.
var commandFactories []func(*Options) *cobra.Command

func register(f func(*Options) *cobra.Command) { commandFactories = append(commandFactories, f) }

// Main runs the CLI, with extra commands added to the tree, and returns the
// process exit code.
func Main(args []string, extra ...Command) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	cmd := newRootCmd(extra...)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(ctx); err != nil {
		var ee *ExitError
		if errors.As(err, &ee) {
			return ee.Code
		}
		var already *daemon.AlreadyRunningError
		if errors.As(err, &already) {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 3
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

// Tree returns the command tree with extra commands added (used by
// hack/gendocs to write the CLI reference).
func Tree(extra ...Command) *cobra.Command { return newRootCmd(extra...) }

func newRootCmd(extra ...Command) *cobra.Command {
	opts := &Options{}
	root := &cobra.Command{
		Use:           "icaro",
		Short:         "Ícaro runs many coding agents in parallel, each in an isolated session",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&opts.configPath, "config", "", "config file (default: $ICARO_CONFIG or ~/.icaro/config/icaro.yaml)")
	root.PersistentFlags().StringVar(&opts.home, "home", "", "state root (default: $ICARO_HOME or ~/.icaro)")
	root.AddCommand(newVersionCmd())
	for _, f := range commandFactories {
		root.AddCommand(f(opts))
	}
	for _, c := range extra {
		cmd := c.New(opts)
		if c.HostOnly {
			if cmd.Annotations == nil {
				cmd.Annotations = map[string]string{}
			}
			cmd.Annotations[hostOnlyKey] = "true"
		}
		parentCmd(root, c.Parent).AddCommand(cmd)
	}
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error { return requireHost(cmd) }
	return root
}

// parentCmd finds the group a Command joins; a missing group is a wiring
// bug, so it panics rather than hide the command.
func parentCmd(root *cobra.Command, name string) *cobra.Command {
	if name == "" {
		return root
	}
	for _, c := range root.Commands() {
		if c.Name() == name {
			return c
		}
	}
	panic("icaro: no command group " + name)
}

// daemonSupported reports whether the daemon runs on this platform
// (replaced in tests).
var daemonSupported = platform.DaemonSupported

// errClientOnly explains the Windows build (ADR 0039).
const errClientOnly = "on Windows icaro is a client of a daemon running elsewhere (WSL2, Linux or macOS): "

// requireHost refuses a host-only command where no daemon can run.
func requireHost(cmd *cobra.Command) error {
	if daemonSupported() {
		return nil
	}
	if c := hostOnlyCmd(cmd); c != nil {
		return fmt.Errorf(errClientOnly+"run %q on the machine that runs the daemon", c.CommandPath())
	}
	return nil
}

// loadConfig resolves configuration for commands that need it.
func (o *Options) LoadConfig() (*config.Config, error) {
	if o.home != "" {
		// The home flag also decides where the default config file lives.
		_ = os.Setenv("ICARO_HOME", o.home)
	}
	cfg, err := config.Load(o.configPath)
	if err != nil {
		return nil, err
	}
	if o.home != "" {
		cfg.Home = o.home
	}
	return cfg, cfg.Validate()
}

// ConfigPath is the --config flag ("" for the default location).
func (o *Options) ConfigPath() string { return o.configPath }

// daemonArgs are the global flags forwarded to a background daemon.
func (o *Options) DaemonArgs() []string {
	var args []string
	if o.configPath != "" {
		args = append(args, "--config", o.configPath)
	}
	if o.home != "" {
		args = append(args, "--home", o.home)
	}
	return args
}

// client returns an API client for the daemon: TCP when daemon.url is set
// (token required), otherwise the local Unix socket, starting the daemon
// in the background when it is not running.
func (o *Options) Client(ctx context.Context) (*apiclient.Client, error) {
	cfg, err := o.LoadConfig()
	if err != nil {
		return nil, err
	}
	if cfg.Daemon.URL != "" {
		if cfg.Daemon.Token == "" {
			return nil, errors.New("daemon.url is set but no token: set daemon.token or ICARO_DAEMON__TOKEN")
		}
		return apiclient.New(cfg.Daemon.URL, cfg.Daemon.Token), nil
	}
	if !daemonSupported() {
		return nil, errors.New(errClientOnly + "set daemon.url and daemon.token (ICARO_DAEMON__URL, ICARO_DAEMON__TOKEN)")
	}
	l := cfg.Layout()
	if err := daemon.EnsureRunning(ctx, l, o.DaemonArgs()); err != nil {
		return nil, fmt.Errorf("reach daemon: %w", err)
	}
	return apiclient.NewWithHTTP(daemon.SocketBaseURL, "", daemon.HTTPClient(l, 0)), nil
}

func newVersionCmd() *cobra.Command {
	var long bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the icaro version",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if long {
				fmt.Fprintf(cmd.OutOrStdout(), "icaro %s %s/%s %s\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version())
				return nil
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version)
			return err
		},
	}
	cmd.Flags().BoolVar(&long, "long", false, "include platform and Go version")
	return cmd
}
