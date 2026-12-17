package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
)

func init() { register(newSessionCmd) }

func printSessions(w io.Writer, ss []*apiclient.Session) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tPROFILE\tSTATUS\tBRANCH\tWORKTREE")
	for _, s := range ss {
		status := s.Status
		if s.Error != "" && s.Status != apiclient.SessionRunning {
			status += " (" + s.Error + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Kind, s.Profile, status, dash(s.Branch), s.WorktreePath)
	}
	return tw.Flush()
}

func remoteOrOrigin(r string) string {
	if r == "" {
		return "origin"
	}
	return r
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newSessionCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{Use: "session", Aliases: []string{"sessions"}, Short: "Manage sessions: worktree + isolated agent container"}
	var asJSON bool
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "print JSON")
	show := func(cmd *cobra.Command, s *apiclient.Session) error {
		if asJSON {
			return PrintJSON(cmd.OutOrStdout(), s)
		}
		return printSessions(cmd.OutOrStdout(), []*apiclient.Session{s})
	}

	var req apiclient.CreateSessionRequest
	create := &cobra.Command{
		Use:   "create [NAME]",
		Short: "Create a worktree on branch icaro/NAME and start an agent session for it",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				req.Name = args[0]
			}
			if req.RepoPath == "" {
				req.RepoPath, _ = os.Getwd()
			}
			abs, err := filepath.Abs(req.RepoPath)
			if err != nil {
				return err
			}
			req.RepoPath = abs
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			s, err := c.CreateSession(cmd.Context(), req)
			if err != nil {
				return err
			}
			if err := show(cmd, s); err != nil {
				return err
			}
			if s.Status == apiclient.SessionQueued {
				fmt.Fprintln(cmd.ErrOrStderr(), "queued: the active-session cap is reached; it starts when another session stops")
			}
			return nil
		},
	}
	create.Flags().StringVar(&req.RepoPath, "repo", "", "repository path (default: current directory)")
	create.Flags().StringVar(&req.Profile, "profile", "", "profile (default: sessions.default_profile)")
	create.Flags().StringVar(&req.Base, "base", "", "commit-ish the new branch starts from (default: HEAD)")

	var project, kind, status string
	list := &cobra.Command{
		Use:   "list",
		Short: "List sessions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			ss, err := c.ListSessions(cmd.Context(), project, kind, status)
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), ss)
			}
			return printSessions(cmd.OutOrStdout(), ss)
		},
	}
	list.Flags().StringVar(&project, "project", "", "filter by project name")
	list.Flags().StringVar(&kind, "kind", "", "agent | run | step | assist | bot")
	list.Flags().StringVar(&status, "status", "", "filter by status")

	one := func(use, short string, fn func(ctx context.Context, c *apiclient.Client, id string) (*apiclient.Session, error)) *cobra.Command {
		return &cobra.Command{
			Use: use + " ID", Short: short, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, err := opts.Client(cmd.Context())
				if err != nil {
					return err
				}
				s, err := fn(cmd.Context(), c, args[0])
				if err != nil {
					return err
				}
				return show(cmd, s)
			},
		}
	}
	get := one("get", "Show a session", func(ctx context.Context, c *apiclient.Client, id string) (*apiclient.Session, error) {
		return c.GetSession(ctx, id)
	})
	stop := one("stop", "Stop a session's container (worktree and home are kept)", func(ctx context.Context, c *apiclient.Client, id string) (*apiclient.Session, error) {
		return c.StopSession(ctx, id)
	})
	start := one("start", "Restart a stopped or orphaned session", func(ctx context.Context, c *apiclient.Client, id string) (*apiclient.Session, error) {
		return c.StartSession(ctx, id)
	})

	var yes, keep bool
	rm := &cobra.Command{
		Use:   "rm ID",
		Short: "Remove a session and its worktree (the branch is kept)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				what := "and its worktree"
				if keep {
					what = "(keeping its worktree)"
				}
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), fmt.Sprintf("Remove session %s %s? Uncommitted changes are lost.", args[0], what))
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			return c.RemoveSession(cmd.Context(), args[0], keep)
		},
	}
	rm.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	rm.Flags().BoolVar(&keep, "keep-worktree", false, "keep the worktree directory")

	var pushReq apiclient.PushRequest
	var pushYes bool
	push := &cobra.Command{
		Use:   "push ID",
		Short: "Push the session's branch from the host with your git credentials",
		Long: "Push the session's own branch (icaro/NAME) to a remote configured in the repository, from the host, " +
			"with your git credentials, so agent containers never hold any. Only that branch is pushed (no tags, no " +
			"submodules); host git runs with hooks and fsmonitor disabled and the file transport refused, because the " +
			"agent controlled the worktree. --force-with-lease overwrites the remote branch only while it still points " +
			"where your remote-tracking ref says (fetch first); a plain force push is never done.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if pushReq.ForceWithLease && !pushYes {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), fmt.Sprintf("Overwrite the remote branch of session %s on %s if it moved?", args[0], remoteOrOrigin(pushReq.Remote)))
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			res, err := c.PushSession(cmd.Context(), args[0], pushReq)
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), res)
			}
			verb := "pushed"
			if res.Forced {
				verb = "force-pushed (with lease)"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s (%s) to %s\n", verb, res.Branch, short12(res.Commit), res.Remote)
			return nil
		},
	}
	push.Flags().StringVar(&pushReq.Remote, "remote", "origin", "name of a remote configured in the repository")
	push.Flags().BoolVar(&pushReq.ForceWithLease, "force-with-lease", false, "overwrite the remote branch if it still matches your remote-tracking ref")
	push.Flags().BoolVar(&pushYes, "yes", false, "do not ask before --force-with-lease")

	projects := &cobra.Command{
		Use:   "projects",
		Short: "List projects (repositories with sessions)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			ps, err := c.ListProjects(cmd.Context())
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tROOT\tREMOTE")
			for _, p := range ps {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, p.RootPath, dash(p.Remote))
			}
			return tw.Flush()
		},
	}
	var desktopPrint bool
	desktop := &cobra.Command{
		Use:   "desktop ID",
		Short: "Open the session's desktop (its computer's screen and browser) in the web UI",
		Long: "Open the session's desktop (its computer's screen and browser) in the web UI.\n\n" +
			"The session's profile needs a desktop (`desktop: {enabled: true}`) or a computer profile (`computer: NAME`). " +
			"Either gives the session a computer, a browser in a container of its own, which the desktop shows, started " +
			"if it is not running. Whoever opens the desktop can take control and type into that browser, so it needs " +
			"write scope, and every open and close is recorded in `icaro vault audit`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			s, err := c.GetSession(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return openUI(cmd, opts, "#/sessions/"+url.PathEscape(s.ID)+"/desktop", desktopPrint)
		},
	}
	desktop.Flags().BoolVar(&desktopPrint, "print", false, "print the link instead of opening a browser")

	cmd.AddCommand(create, list, get, stop, start, rm, push, desktop, projects)
	return cmd
}
