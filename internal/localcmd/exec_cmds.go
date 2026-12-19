package localcmd

import (
	"context"
	"errors"
	"fmt"
	"icaro/internal/apiclient"
	"icaro/internal/app"
	"icaro/internal/cli"
	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/container/sandbox"
	"icaro/internal/doctor"
	"icaro/internal/store"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

func init() {
	registerHost("", newShCmd)
	registerHost("", func(o *cli.Options) *cobra.Command { return newAgentCmd(o, "claude") })
	registerHost("", func(o *cli.Options) *cobra.Command { return newAgentCmd(o, "codex") })
	registerHost("", func(o *cli.Options) *cobra.Command { return newAgentCmd(o, "gemini") })
	registerHost("", newLoginCmd)
	registerHost("session", newSessionAttachCmd)
	extraDoctorChecks = append(extraDoctorChecks, func(_ context.Context, cfg *config.Config, st *store.Store, eng *docker.Engine) []doctor.Check {
		return app.SessionChecks(cfg, st, eng)
	})
}

// execInSession runs argv in the session container with TTY passthrough
// and propagates the exit code. While it runs, it holds a terminal lease,
// so an automatic update does not restart the daemon under it.
func execInSession(ctx context.Context, opts *cli.Options, c *apiclient.Client, info *apiclient.SessionExec, argv []string) error {
	cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}
	defer holdTerminal(ctx, c, info.SessionID)()
	if len(argv) == 0 {
		argv = container.ShellCommand
	}
	tty := host.isTerminal(os.Stdin) && host.isTerminal(os.Stdout)
	args := container.ExecArgs(container.ExecOptions{
		Container: info.ContainerID, User: info.User, Workdir: info.Workdir, TTY: tty, Interactive: true, Cmd: argv,
	})
	return runDockerCLI(ctx, cfg.Docker.Host, args)
}

// leaseRetry is the first wait before a terminal lease is taken again;
// it doubles up to leaseRetryMax.
var (
	leaseRetry    = time.Second
	leaseRetryMax = 10 * time.Second
)

// holdTerminal holds the session's terminal lease in the background until
// the returned stop is called (ADR 0060). A lease the daemon drops, as it
// does when it restarts for an update, is taken again, so the new daemon
// sees the terminal too. A daemon that does not know the session, or the
// route (an older daemon), or refuses the token is not asked again: the
// terminal works without a lease.
func holdTerminal(ctx context.Context, c *apiclient.Client, id string) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait := leaseRetry
		for {
			err := c.HoldTerminal(ctx, id, func() { wait = leaseRetry })
			var ae *apiclient.Error
			if ctx.Err() != nil || errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, leaseRetryMax)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// runDockerCLI runs the docker CLI attached to our stdio, against
// dockerHost (config docker.host) when set so it reaches the same engine
// as the daemon; "" keeps the user's environment. A later DOCKER_HOST
// entry wins, and DOCKER_HOST overrides the CLI's current context.
func runDockerCLI(ctx context.Context, dockerHost string, args []string) error {
	var env []string
	if dockerHost != "" {
		env = []string{"DOCKER_HOST=" + dockerHost}
	}
	err := host.run(ctx, "docker", args, env)
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &cli.ExitError{Code: container.ExitCode(err)}
	}
	return err
}

// ensureForCwd returns a running session for the current repository.
func ensureForCwd(ctx context.Context, c *apiclient.Client, profile string) (*apiclient.SessionExec, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	s, err := c.EnsureSession(ctx, apiclient.CreateSessionRequest{RepoPath: wd, Profile: profile})
	if err != nil {
		return nil, err
	}
	if s.Status != apiclient.SessionRunning {
		return nil, fmt.Errorf("session %s is %s %s", s.ID, s.Status, s.Error)
	}
	return c.SessionExec(ctx, s.ID)
}

func newShCmd(opts *cli.Options) *cobra.Command {
	var profile string
	cmd := &cobra.Command{
		Use:   "sh [SESSION] [-- CMD...]",
		Short: "Open a shell in a session (the current repository's, created on demand)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			var info *apiclient.SessionExec
			dash := cmd.ArgsLenAtDash()
			if len(args) > 0 && dash != 0 {
				info, err = c.SessionExec(cmd.Context(), args[0])
				args = args[1:]
			} else {
				info, err = ensureForCwd(cmd.Context(), c, profile)
			}
			if err != nil {
				return err
			}
			return execInSession(cmd.Context(), opts, c, info, args)
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "profile for a new session (default: sessions.default_profile)")
	return cmd
}

// newAgentCmd runs an agent CLI inside the current repository's session.
// All arguments pass through to the agent unchanged.
func newAgentCmd(opts *cli.Options, agent string) *cobra.Command {
	return &cobra.Command{
		Use:                agent + " [ARGS...]",
		Short:              "Run " + agent + " in an isolated session for the current repository",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			profile := os.Getenv("ICARO_PROFILE")
			if profile == "" {
				profile = agent
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			info, err := ensureForCwd(cmd.Context(), c, profile)
			if err != nil {
				return err
			}
			if len(info.AgentCmd) == 0 {
				return fmt.Errorf("profile %s has no agent; use `icaro sh`", profile)
			}
			return execInSession(cmd.Context(), opts, c, info, append(append([]string{}, info.AgentCmd...), args...))
		},
	}
}

func newLoginCmd(opts *cli.Options) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "login PROFILE",
		Short: "Log the profile's agent in once; the login seeds every session of the profile",
		Long: "Log the profile's agent in once; the login seeds every session of the profile.\n\n" +
			"The login rewrites the profile's home seed, which running sessions may be using, so it is refused " +
			"while sessions of the profile are queued, starting, or running on overlay homes; stop them first, or pass --force. " +
			"While the login runs, new sessions of the profile wait and start when it ends.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			info, err := c.PrepareLogin(cmd.Context(), args[0], force)
			if err != nil {
				return err
			}
			// Sessions of the profile wait while the login runs; let them
			// go however it ends (the daemon also drops a stale lease).
			defer func() { _ = c.EndLogin(context.WithoutCancel(cmd.Context()), args[0]) }()
			seccomp := filepath.Join(cfg.Layout().RunDir(), "seccomp.json")
			if err := os.WriteFile(seccomp, []byte(sandbox.SeccompProfile()), 0o600); err != nil {
				return err
			}
			dargs := loginArgs(info, seccomp, host.isTerminal(os.Stdin))
			fmt.Fprintf(cmd.ErrOrStderr(), "logging in %s; the seed lives in %s (never your host ~/.claude)\n", info.Profile, info.SeedDir)
			return runDockerCLI(cmd.Context(), cfg.Docker.Host, dargs)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "log in even while sessions of the profile use its home seed")
	return cmd
}

// loginArgs builds `docker run` for a login under the container baseline,
// with the seed mounted read-write and egress confined to the profile.
func loginArgs(info *apiclient.LoginInfo, seccompFile string, tty bool) []string {
	args := []string{"run", "--rm", "-i"}
	if tty {
		args = append(args, "-t")
	}
	args = append(args,
		"--user", info.User, "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=256m",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--security-opt", "seccomp="+seccompFile,
		"--pids-limit", "256", "--memory", "1g", "--network", info.Egress.Network,
		"-e", "HOME="+container.HomePath, "-v", info.SeedDir+":"+container.HomePath, "-w", container.HomePath,
	)
	for _, e := range info.Egress.Env {
		args = append(args, "-e", e)
	}
	args = append(args, info.Image)
	return append(args, info.Command...)
}

// newSessionAttachCmd is `icaro session attach`: exec into a session with a TTY.
func newSessionAttachCmd(opts *cli.Options) *cobra.Command {
	return &cobra.Command{
		Use:   "attach ID [-- CMD...]",
		Short: "Open the session's agent (or a shell) with a TTY",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			info, err := c.SessionExec(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			run := args[1:]
			if len(run) == 0 {
				run = info.AgentCmd
			}
			return execInSession(cmd.Context(), opts, c, info, run)
		},
	}
}
