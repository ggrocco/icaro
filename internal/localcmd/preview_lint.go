package localcmd

import (
	"fmt"
	"icaro/internal/apiclient"
	"icaro/internal/app"
	"icaro/internal/cli"

	"github.com/spf13/cobra"
)

func init() { register("preview", newPreviewLintCmd) }

// newPreviewLintCmd is `icaro preview lint`: the compose policy check, run
// against the local configuration and store so it works without a daemon.
func newPreviewLintCmd(opts *cli.Options) *cobra.Command {
	return &cobra.Command{
		Use:   "lint [PATH]",
		Short: "Check a worktree's compose file against the preview policy (works without the daemon)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := cli.PreviewPath(args)
			if err != nil {
				return err
			}
			cfg, err := opts.LoadConfig()
			if err != nil {
				return err
			}
			st, err := openStore(cmd.Context(), cfg)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			m := app.NewPreviewManager(cfg, st, nil, nil)
			lint, err := m.Lint(cmd.Context(), path)
			if err != nil {
				return err
			}
			res, err := toWire[apiclient.PreviewLint](lint)
			if err != nil {
				return err
			}
			if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
				if err := cli.PrintJSON(cmd.OutOrStdout(), res); err != nil {
					return err
				}
			} else {
				cli.PrintLint(cmd.OutOrStdout(), res)
			}
			if len(res.Blocked) > 0 {
				return fmt.Errorf("%d blocked finding(s)", len(res.Blocked))
			}
			return nil
		},
	}
}
