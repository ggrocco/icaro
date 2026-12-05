package localcmd

import (
	"os"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"icaro/internal/cli"
	"icaro/internal/clientconfig"
	"icaro/internal/config"
	"icaro/internal/paths"
)

// config show prints the daemon's settings, so it is a local command: the
// API-client commands load only the client's (ADR 0047).
func init() { register("", newConfigCmd) }

// loadConfig loads and validates the daemon's settings, honouring the
// global --config and --home flags.
func loadConfig(opts *cli.Options) (*config.Config, error) {
	if opts.Home() != "" {
		// The home flag also decides where the default config file lives.
		_ = os.Setenv(paths.RootEnv, opts.Home())
	}
	cfg, err := config.Load(opts.ConfigPath())
	if err != nil {
		return nil, err
	}
	if opts.Home() != "" {
		cfg.Home = opts.Home()
	}
	return cfg, cfg.Validate()
}

func newConfigCmd(opts *cli.Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect configuration",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Print the effective configuration as YAML (token redacted)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			client, err := opts.ClientConfig()
			if err != nil {
				return err
			}
			doc, err := showConfig(cfg, client)
			if err != nil {
				return err
			}
			return yaml.NewEncoder(cmd.OutOrStdout()).Encode(doc)
		},
	})
	return cmd
}

// showConfig is the daemon's settings with the client's daemon.url and
// daemon.token (redacted) put back in the daemon block, in field order.
func showConfig(cfg *config.Config, client *clientconfig.Settings) (*yaml.Node, error) {
	var doc yaml.Node
	if err := doc.Encode(cfg); err != nil {
		return nil, err
	}
	token := client.Daemon.Token
	if token != "" {
		token = "***"
	}
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Value != "daemon" {
			continue
		}
		block := doc.Content[i+1]
		for _, kv := range [][2]string{{"url", client.Daemon.URL}, {"token", token}} {
			k := &yaml.Node{Kind: yaml.ScalarNode, Value: kv[0]}
			v := &yaml.Node{Kind: yaml.ScalarNode, Value: kv[1]}
			if kv[1] == "***" {
				v.Style = yaml.SingleQuotedStyle
			}
			block.Content = append(block.Content, k, v)
		}
	}
	return &doc, nil
}
