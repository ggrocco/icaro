package localcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
	"icaro/internal/cli"
	"icaro/internal/daemon"
	"icaro/internal/paths"
	"icaro/internal/update"
)

func init() { registerHost("", newUpdateCmd) }

// currentVersion is the running binary's version (replaced in tests).
var currentVersion = cli.Version

func newUpdateCmd(opts *cli.Options) *cobra.Command {
	var check, rollback, yes, noRestart bool
	var target, skip string
	var h handoff
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update icaro to the latest signed release (or --rollback)",
		Long: `Downloads the release archive, checksums.txt and its ed25519 signature,
verifies both, smoke-tests the new binary, swaps it in atomically and keeps
the previous binary for --rollback. A running daemon is handed off to the new
binary: it is stopped, a SQLite database is snapshotted under ~/.icaro/backups,
and the new daemon is started and must answer with the new version within 60s,
else the binary and the snapshot are rolled back. Sessions re-attach.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			if h.watch {
				return runWatch(cmd.Context(), opts, cfg, h, cmd.ErrOrStderr())
			}
			exe, err := host.executable()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			restart := func() error {
				if noRestart {
					return nil
				}
				// A daemon the login service runs is restarted through it.
				var sv update.Supervisor
				if m, err := serviceManager(opts, cfg, exe); err == nil {
					sv = m
				}
				restarted, err := update.RestartDaemon(cmd.Context(), cfg.Layout(), exe, opts.DaemonArgs(), sv)
				if err != nil {
					return fmt.Errorf("binary updated, but restarting the daemon failed: %w", err)
				}
				if restarted {
					fmt.Fprintln(out, "daemon restarted")
				}
				return nil
			}
			if rollback {
				if !yes {
					return errors.New("rollback replaces the installed binary; re-run with --yes")
				}
				if err := update.Rollback(exe); err != nil {
					return err
				}
				fmt.Fprintf(out, "restored %s from %s\n", exe, update.PrevPath(exe))
				return restart()
			}

			if skip != "" {
				c, err := opts.Client(cmd.Context())
				if err != nil {
					return err
				}
				st, err := c.SkipUpdate(cmd.Context(), skip)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "the daemon will not offer %s again; a later release will be offered\n", st.Skipped)
				return nil
			}
			// With a daemon running, --check asks it: the answer is the one
			// every client shows, and the check is recorded there.
			if check && target == "" {
				if st, ok := daemonUpdateCheck(cmd.Context(), cfg.Layout()); ok {
					printDaemonUpdate(out, st)
					return nil
				}
			}
			hc := update.Client(currentVersion(), 5*time.Minute)
			u := &update.Updater{Exe: exe, Current: currentVersion(), Source: update.NewSource(cfg.Update.BaseURL, hc), HTTP: hc}
			plan, err := u.Check(cmd.Context())
			if target != "" {
				plan = update.Plan{Current: currentVersion(), Latest: target, Available: true, Release: u.Source.At(target)}
				err = nil
			}
			if err != nil {
				return err
			}
			if !plan.Available {
				fmt.Fprintf(out, "icaro %s is up to date (latest %s)\n", plan.Current, plan.Latest)
				return nil
			}
			fmt.Fprintf(out, "update available: %s -> %s\n", plan.Current, plan.Latest)
			if check {
				return nil
			}
			if !yes {
				return errors.New("re-run with --yes to install it")
			}
			key := cfg.Update.PublicKey
			if key == "" {
				key = update.DefaultPublicKey
			}
			pub, err := update.ParsePublicKey(key)
			if err != nil {
				return fmt.Errorf("cannot verify releases: %w (set update.public_key)", err)
			}
			u.PublicKey = pub
			if err := u.Apply(cmd.Context(), plan.Release); err != nil {
				return err
			}
			fmt.Fprintf(out, "installed %s at %s (previous kept as %s)\n", plan.Latest, exe, update.PrevPath(exe))
			if noRestart {
				return nil
			}
			// The same watcher as an automatic install: the daemon comes
			// back on the new binary, or the update is rolled back.
			ran, err := handOffManually(cmd.Context(), opts, cfg, exe, currentVersion(), plan.Latest, out)
			if err != nil {
				return fmt.Errorf("binary updated, but the daemon did not come back on it: %w", err)
			}
			if ran {
				fmt.Fprintf(out, "daemon restarted on %s\n", plan.Latest)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "only report whether an update is available")
	cmd.Flags().BoolVar(&rollback, "rollback", false, "restore the binary kept by the last update")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm replacing the installed binary")
	cmd.Flags().BoolVar(&noRestart, "no-restart", false, "do not restart a running daemon")
	cmd.Flags().StringVar(&target, "version", "", "install this version instead of the latest (e.g. v0.3.0)")
	cmd.Flags().StringVar(&skip, "skip", "", "tell the daemon not to offer this version again (e.g. v0.3.0)")
	for _, f := range []string{"check", "rollback", "version", "yes"} {
		cmd.MarkFlagsMutuallyExclusive("skip", f)
	}
	// The handoff watcher the daemon starts from the previous binary
	// (ADR 0060); not for people.
	cmd.Flags().BoolVar(&h.watch, "watch-handoff", false, "run the update handoff watcher")
	cmd.Flags().StringVar(&h.from, "from", "", "the version handed off from")
	cmd.Flags().StringVar(&h.to, "to", "", "the version handed off to")
	cmd.Flags().StringVar(&h.exe, "exe", "", "the binary the new version was swapped into")
	cmd.Flags().StringVar(&h.snapshot, "snapshot", "", "the database snapshot to restore on rollback")
	cmd.Flags().BoolVar(&h.service, "service", false, "the login service runs the daemon")
	for _, f := range []string{"watch-handoff", "from", "to", "exe", "snapshot", "service"} {
		_ = cmd.Flags().MarkHidden(f)
	}
	return cmd
}

// daemonUpdateCheck asks a running daemon to check for a release. It
// reports false when no daemon answers, and the caller checks directly.
func daemonUpdateCheck(ctx context.Context, l paths.Layout) (*apiclient.UpdateStatus, bool) {
	st, err := daemon.Probe(ctx, l)
	if err != nil || !st.Running || !st.SocketOK {
		return nil, false
	}
	c := apiclient.NewWithHTTP(daemon.SocketBaseURL, "", daemon.HTTPClient(l, time.Minute))
	us, err := c.CheckUpdate(ctx)
	if err != nil {
		// Checks may be off, or the source down: the last answer still
		// says what the daemon knows.
		if us, err = c.UpdateStatus(ctx); err != nil || us.LastSuccess.IsZero() {
			return nil, false
		}
	}
	return us, true
}

func printDaemonUpdate(w io.Writer, st *apiclient.UpdateStatus) {
	switch {
	case st.Available:
		fmt.Fprintf(w, "update available: %s -> %s\n", st.Current, st.Latest)
		switch st.Install.Mode {
		case apiclient.UpdateModePackageManager:
			fmt.Fprintf(w, "installed by a package manager: run %s\n", st.Install.Command)
		case apiclient.UpdateModeUnsupported:
			fmt.Fprintf(w, "the daemon cannot update itself: %s\n", st.Install.Reason)
		}
	case st.Latest != "" && (st.Latest == st.Skipped || st.Latest == st.Failed):
		fmt.Fprintf(w, "icaro %s: %s is not offered (skipped or rolled back); icaro update --version %s --yes installs it\n", st.Current, st.Latest, st.Latest)
	default:
		fmt.Fprintf(w, "icaro %s is up to date (latest %s)\n", st.Current, st.Latest)
	}
	if st.Pending != "" {
		fmt.Fprintf(w, "%s is staged, waiting for %s\n", st.Pending, st.Waiting)
	}
	if li := st.LastInstall; li.Outcome == apiclient.UpdateRolledBack {
		fmt.Fprintf(w, "the install of %s was rolled back: %s\n", li.Version, li.Error)
	}
	if st.LastError != "" {
		fmt.Fprintf(w, "the last check failed: %s\n", st.LastError)
	}
}
