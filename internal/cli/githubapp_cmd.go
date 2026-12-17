package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
)

// pollEvery is how often `github-app create` asks the daemon whether the
// flow finished (tests shorten it).
var pollEvery = 2 * time.Second

// newGitHubAppCmd is `icaro integration github-app` (ADR 0041).
func newGitHubAppCmd(opts *Options, asJSON *bool) *cobra.Command {
	cmd := &cobra.Command{Use: "github-app", Short: "Set up the GitHub App the github integration authenticates as (ADR 0041)"}

	var org, name, integ string
	var noBrowser bool
	create := &cobra.Command{
		Use:   "create",
		Short: "Create a GitHub App with GitHub's App Manifest flow, and store its credentials",
		Long: "Builds a GitHub App manifest from the integration's actions and events, and opens\n" +
			"GitHub's \"new App\" page in the browser. When you create the App there, GitHub\n" +
			"redirects to the daemon, which stores github.app_id, github.app_private_key and\n" +
			"github.webhook_secret, bound to the GitHub host, and prints the install link.\n" +
			"The App's OAuth client secret is discarded. Without daemon.public_url the App's\n" +
			"webhook is inactive: actions work, triggers do not. The link is valid for ten minutes.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			c, err := opts.Client(ctx)
			if err != nil {
				return err
			}
			fl, err := c.BeginGitHubApp(ctx, integ, org, name)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Open this link to create the App on GitHub (valid until %s):\n  %s\n", fl.ExpiresAt.Local().Format("15:04"), fl.StartURL)
			if !noBrowser {
				_ = console.open(fl.StartURL)
			}
			fmt.Fprintln(w, "Waiting for GitHub to redirect back to the daemon...")
			done, err := waitFlow(ctx, c, fl)
			if err != nil {
				return err
			}
			if *asJSON {
				return intgJSON(w, done)
			}
			printFlow(w, done)
			return nil
		},
	}
	create.Flags().StringVar(&org, "org", "", "create the App in this GitHub organisation (default: your account)")
	create.Flags().StringVar(&name, "name", "", "the App's name (default: icaro-<random>)")
	create.Flags().StringVar(&integ, "integration", "github", "the integration the App is for")
	create.Flags().BoolVar(&noBrowser, "no-browser", false, "print the link without opening a browser")

	var appID, keyFile string
	use := &cobra.Command{
		Use:   "use --app-id ID --key-file FILE",
		Short: "Use an existing GitHub App: check its id and private key with GitHub, then store them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			key, err := os.ReadFile(keyFile) //nolint:gosec // the user names their own key file
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			c, err := opts.Client(ctx)
			if err != nil {
				return err
			}
			app, err := c.UseGitHubApp(ctx, integ, appID, string(key))
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if *asJSON {
				return intgJSON(w, app)
			}
			printApp(w, app)
			return nil
		},
	}
	use.Flags().StringVar(&appID, "app-id", "", "the App's id (its settings page shows it)")
	use.Flags().StringVar(&keyFile, "key-file", "", "the App's private key (.pem), as GitHub downloads it")
	use.Flags().StringVar(&integ, "integration", "github", "the integration the App is for")
	_ = use.MarkFlagRequired("app-id")
	_ = use.MarkFlagRequired("key-file")

	cmd.AddCommand(create, use)
	return cmd
}

// waitFlow polls the flow until it is done, failed or gone.
func waitFlow(ctx context.Context, c *apiclient.Client, fl *apiclient.GitHubAppFlow) (*apiclient.GitHubAppFlow, error) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
		}
		got, err := c.GitHubAppFlow(ctx, fl.ID)
		if apiclient.IsNotFound(err) {
			return nil, errors.New("the setup link expired before GitHub redirected back; run icaro integration github-app create again")
		}
		if err != nil {
			return nil, err
		}
		switch got.Status {
		case "done":
			return got, nil
		case "failed":
			return nil, fmt.Errorf("GitHub App setup failed: %s", got.Error)
		}
	}
}

func printFlow(w io.Writer, fl *apiclient.GitHubAppFlow) {
	if fl.App != nil {
		printApp(w, fl.App)
	}
	if !fl.WebhookActive {
		fmt.Fprintln(w, "Its webhook is inactive, since the daemon has no daemon.public_url: actions work, triggers do not.")
	}
}

func printApp(w io.Writer, a *apiclient.GitHubAppInfo) {
	fmt.Fprintf(w, "GitHub App %s (id %s) is set up; its credentials are stored in the daemon.\n", intgDash(a.Slug), a.AppID)
	if a.InstallURL != "" {
		fmt.Fprintf(w, "Install it on the repositories Ícaro should reach:\n  %s\n", a.InstallURL)
	}
}

// printAppStatus is `icaro integration status NAME` for an integration
// with GitHub App auth.
func printAppStatus(w io.Writer, st *apiclient.GitHubAppStatus) error {
	switch st.Mode {
	case "app":
		slug := ""
		if st.App != nil && st.App.Slug != "" {
			slug = ", " + st.App.Slug
		}
		fmt.Fprintf(w, "%s: GitHub App (app id %s%s) on %s\n", st.Integration, st.AppID, slug, st.Host)
	case "token":
		fmt.Fprintf(w, "%s: token (%s.token) on %s; no GitHub App (icaro integration github-app create sets one up)\n", st.Integration, st.Integration, st.Host)
	default:
		fmt.Fprintf(w, "%s: no credentials on %s; run icaro integration github-app create, or icaro credential add %s\n", st.Integration, st.Host, st.Integration)
	}
	if st.App != nil && st.App.InstallURL != "" {
		fmt.Fprintf(w, "install: %s\n", st.App.InstallURL)
	}
	if e := st.LastTokenError; e != nil {
		fmt.Fprintf(w, "last token error (%s): %s\n", e.At.Local().Format(time.DateTime), e.Error)
	}
	if len(st.Installations) == 0 {
		fmt.Fprintln(w, "installations: none recorded")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "INSTALLATION\tACCOUNT\tTYPE\tREPOSITORIES\tSTATE")
	for _, in := range st.Installations {
		state := "active"
		switch {
		case in.Removed:
			state = "removed"
		case in.Suspended:
			state = "suspended"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", in.ID, intgDash(in.Account), intgDash(in.TargetType), intgDash(in.RepositorySelection), state)
	}
	return tw.Flush()
}
