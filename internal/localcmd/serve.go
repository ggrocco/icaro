package localcmd

import (
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/app"
	"icaro/internal/cli"
	"icaro/internal/daemon"
)

func init() { registerHost("", newServeCmd) }

func newServeCmd(opts *cli.Options) *cobra.Command {
	var logLevel, listen string
	var background, pprofOn, allowRemote bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the daemon (one per user; Unix socket, optional TCP with --listen)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			if listen != "" {
				cfg.Daemon.Listen = listen
			}
			if allowRemote {
				cfg.Daemon.AllowRemote = true
			}
			if err := cfg.Validate(); err != nil {
				return err
			}
			if pprofOn {
				cfg.Daemon.Pprof = true
			}
			if background {
				if err := daemon.StartBackground(cmd.Context(), cfg.Layout(), opts.DaemonArgs(), 15*time.Second); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "daemon started; socket %s, log %s\n", cfg.Layout().Socket(), cfg.Layout().DaemonLog())
				return nil
			}
			var lvl slog.Level
			if err := lvl.UnmarshalText([]byte(logLevel)); err != nil {
				return fmt.Errorf("invalid --log-level %q", logLevel)
			}
			log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
			app.Version = currentVersion()
			app.DaemonArgs = opts.DaemonArgs()
			// Only this daemon reads the marker; its children (sessions,
			// the watcher) must not inherit it.
			app.Detached = os.Getenv(daemon.DetachedEnv) == "1"
			_ = os.Unsetenv(daemon.DetachedEnv)
			return app.Serve(cmd.Context(), cfg, log)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "also listen on TCP (e.g. 127.0.0.1:8787); every TCP request needs an API token")
	cmd.Flags().BoolVar(&allowRemote, "allow-remote", false, "let --listen bind a non-loopback address (plain HTTP; prefer a TLS reverse proxy to 127.0.0.1)")
	cmd.Flags().BoolVar(&background, "background", false, "start the daemon detached and return once it answers")
	cmd.Flags().StringVar(&logLevel, "log-level", "info", "debug | info | warn | error")
	cmd.Flags().BoolVar(&pprofOn, "pprof", false, "serve /debug/pprof on the Unix socket only (also daemon.pprof)")
	return cmd
}
