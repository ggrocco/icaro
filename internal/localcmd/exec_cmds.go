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
	"os"
	"os/exec"
	"path/filepath"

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
// and propagates the exit code.
func execInSession(ctx context.Context, opts *cli.Options, info *apiclient.SessionExec, argv []string) error {
	cfg, err := opts.LoadConfig()
	if err != nil {
		return err
	}
	if len(argv) == 0 {
		argv = container.ShellCommand
	}
	tty := cli.IsTerminal(os.Stdin) && cli.IsTerminal(os.Stdout)
	args := container.ExecArgs(container.ExecOptions{
		Container: info.ContainerID, User: info.User, Workdir: info.Workdir, TTY: tty, Interactive: true, Cmd: argv,
	})
	return runDockerCLI(ctx, cfg.Docker.Host, args)
}

// dockerEnv is the docker CLI's environment: environ, pointed at host
// (config docker.host) when set, so the CLI reaches the same engine as
// the daemon. A later DOCKER_HOST entry wins, and DOCKER_HOST overrides
// the CLI's current context.
func dockerEnv(environ []string, host string) []string {
	if host == "" {
		return environ
	}
	return append(append([]string{}, environ...), "DOCKER_HOST="+host)
}

// runDockerCLI runs the docker CLI against host ("" keeps the user's
// environment) attached to our stdio.
func runDockerCLI(ctx context.Context, host string, args []string) error {
	c := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // argv built by container.ExecArgs
	c.Env = dockerEnv(os.Environ(), host)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := c.Run()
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
			return execInSession(cmd.Context(), opts, info, args)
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
			return execInSession(cmd.Context(), opts, info, append(append([]string{}, info.AgentCmd...), args...))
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
			cfg, err := opts.LoadConfig()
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
			dargs := loginArgs(info, seccomp, cli.IsTerminal(os.Stdin))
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
			return execInSession(cmd.Context(), opts, info, run)
		},
	}
}
