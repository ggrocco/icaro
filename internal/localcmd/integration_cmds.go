package localcmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"icaro/internal/cli"
	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/integration"
	"icaro/internal/store"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func init() {
	register("integration", newPackAddCmd)
	register("integration", newPackUpdateCmd)
	register("integration", newPackPushCmd)
	register("integration", newPackRemoveCmd)
	register("integration", newManifestSchemaCmd)
	register("integration", newManifestValidateCmd)
	extraDoctorChecks = append(extraDoctorChecks, func(_ context.Context, cfg *config.Config, st *store.Store, _ *docker.Engine) []doctor.Check {
		return integration.DoctorChecks(cfg.Layout().Integrations(), st, cfg.Daemon.PublicURL)
	})
}

func newPackAddCmd(opts *cli.Options) *cobra.Command {
	var packName string
	var yes bool
	add := &cobra.Command{
		Use:   "add GIT-URL",
		Short: "Install a third-party pack after showing its complete permission summary",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.LoadConfig()
			if err != nil {
				return err
			}
			if err := cfg.Layout().Ensure(); err != nil {
				return err
			}
			packs := integration.NewPacks(cfg.Layout().Integrations(), nil)
			staged, err := packs.Stage(cmd.Context(), args[0], packName)
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), staged.Summary.Format())
			if len(staged.Summary.Integrations) == 0 {
				_ = packs.Discard(staged)
				return errors.New("the pack has no valid manifests")
			}
			if !yes && !intgConfirm(cmd, "Activate this pack?") {
				_ = packs.Discard(staged)
				return errors.New("not activated")
			}
			if err := packs.Activate(staged); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "installed pack %s\n", staged.Name)
			opts.ReloadIfRunning(cmd.Context(), cfg)
			return nil
		},
	}
	add.Flags().StringVar(&packName, "name", "", "pack name (default: derived from the URL)")
	add.Flags().BoolVar(&yes, "yes", false, "activate without asking")
	return add
}

func newPackUpdateCmd(opts *cli.Options) *cobra.Command {
	update := &cobra.Command{
		Use:   "update PACK",
		Short: "Pull a pack's latest commits and show its new permission summary",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.LoadConfig()
			if err != nil {
				return err
			}
			sum, err := integration.NewPacks(cfg.Layout().Integrations(), nil).Update(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), sum.Format())
			opts.ReloadIfRunning(cmd.Context(), cfg)
			return nil
		},
	}
	return update
}

func newPackPushCmd(opts *cli.Options) *cobra.Command {
	push := &cobra.Command{
		Use:   "push PACK",
		Short: "Push a pack's commits (e.g. UI edits to the local pack) to its remote",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.LoadConfig()
			if err != nil {
				return err
			}
			return integration.NewPacks(cfg.Layout().Integrations(), nil).Push(cmd.Context(), args[0])
		},
	}
	return push
}

func newPackRemoveCmd(opts *cli.Options) *cobra.Command {
	var removeYes bool
	remove := &cobra.Command{
		Use:   "remove PACK",
		Short: "Delete an installed pack (requires --yes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !removeYes {
				return errors.New("removing a pack deletes its directory; pass --yes to confirm")
			}
			cfg, err := opts.LoadConfig()
			if err != nil {
				return err
			}
			if err := integration.NewPacks(cfg.Layout().Integrations(), nil).Remove(args[0]); err != nil {
				return err
			}
			opts.ReloadIfRunning(cmd.Context(), cfg)
			return nil
		},
	}
	remove.Flags().BoolVar(&removeYes, "yes", false, "confirm deletion")
	return remove
}

func newManifestSchemaCmd(*cli.Options) *cobra.Command {
	schema := &cobra.Command{
		Use:   "schema",
		Short: "Print the integration manifest JSON Schema",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write(integration.SchemaJSON())
			return err
		},
	}
	return schema
}

func newManifestValidateCmd(*cli.Options) *cobra.Command {
	validate := &cobra.Command{
		Use:   "validate FILE",
		Short: "Validate a manifest file offline",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			m, issues, err := integration.Parse(src)
			if err != nil {
				return err
			}
			if len(issues) > 0 {
				for _, is := range issues {
					fmt.Fprintln(cmd.OutOrStdout(), is.String())
				}
				return fmt.Errorf("%d issue(s)", len(issues))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "valid: %s\n", m.Name)
			return nil
		},
	}
	return validate
}

// intgConfirm asks a yes/no question on the command's stdin.
func intgConfirm(cmd *cobra.Command, question string) bool {
	fmt.Fprintf(cmd.OutOrStdout(), "%s [y/N] ", question)
	line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
