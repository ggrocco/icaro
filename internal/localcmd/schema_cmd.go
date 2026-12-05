package localcmd

import (
	"icaro/internal/cli"
	"icaro/internal/workflow"

	"github.com/spf13/cobra"
)

func init() { register("", func(*cli.Options) *cobra.Command { return newSchemaCmd() }) }

func newSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema",
		Short: "Print the workflow JSON Schema",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write(workflow.SchemaJSON())
			return err
		},
	}
}
