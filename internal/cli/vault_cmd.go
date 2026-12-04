package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
	"icaro/internal/session"
	"icaro/internal/vault"
)

func init() { register(newVaultCmd) }

// secretFields are field names that may only be entered at a hidden prompt
// or on stdin, never as a --field argument (argv is visible to every local
// process and lands in shell history).
var secretFields = []string{"password", "token", "totp_seed", "secret", "api_key", "private_key"}

// defaultSecret is the hidden field `vault set` asks for when --secret is
// not given.
var defaultSecret = map[string]string{vault.KindLogin: "password", vault.KindToken: "token", vault.KindNote: "notes"}

func newVaultCmd(opts *rootOpts) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "vault",
		Short: "Keep passwords and tokens for agents; every access is audited",
		Long: "The vault holds logins, tokens and notes that agent sessions read with the vault_get MCP tool (ADR 0043).\n" +
			"An entry is readable only by sessions of a profile it is granted to. Every read, refusal and change is\n" +
			"recorded in the audit log (icaro vault audit). No command prints a value.",
	}
	cmd.AddCommand(vaultSetCmd(opts), vaultListCmd(opts), vaultRmCmd(opts), vaultGrantCmd(opts, true), vaultGrantCmd(opts, false), vaultAuditCmd(opts))
	return cmd
}

func vaultSetCmd(opts *rootOpts) *cobra.Command {
	var kind, rawURL string
	var fields, secretNames []string
	set := &cobra.Command{
		Use:   "set NAME [--kind login|token|note] [--url URL] [--field username=bot] [--secret password]",
		Short: "Create or replace an entry; secret fields are read from stdin or a hidden prompt, never from argv",
		Example: "  icaro vault set github-bot --kind login --url https://github.com/login --field username=bot\n" +
			"  printf %s \"$TOKEN\" | icaro vault set stripe --kind token",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e := apiclient.VaultEntry{Kind: kind, URL: rawURL, Fields: map[string]string{}}
			for _, f := range fields {
				k, v, ok := strings.Cut(f, "=")
				if !ok || k == "" {
					return fmt.Errorf("--field %q: want NAME=VALUE", f)
				}
				if slices.Contains(secretFields, k) {
					return fmt.Errorf("--field %s: a %s is never taken from the command line; use --secret %s (read from stdin or a hidden prompt)", k, k, k)
				}
				e.Fields[k] = v
			}
			if len(secretNames) == 0 {
				if d, ok := defaultSecret[kind]; ok {
					secretNames = []string{d}
				}
			}
			if len(secretNames) > 1 && !isTerminal(os.Stdin) {
				return errors.New("several --secret fields need a terminal; stdin can carry only one value")
			}
			for _, name := range secretNames {
				if _, dup := e.Fields[name]; dup {
					return fmt.Errorf("field %s is given twice", name)
				}
				v, err := readSecret(fmt.Sprintf("%s for %s: ", name, args[0]), cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if v == "" {
					return fmt.Errorf("empty %s", name)
				}
				e.Fields[name] = v
			}
			c, err := opts.client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.SetVault(cmd.Context(), args[0], e); err != nil {
				return err
			}
			names := make([]string, 0, len(e.Fields))
			for k := range e.Fields {
				names = append(names, k)
			}
			slices.Sort(names)
			fmt.Fprintf(cmd.OutOrStdout(), "stored %s (%s: %s); grant it with `icaro vault grant %s --profile P`\n", args[0], kind, strings.Join(names, ", "), args[0])
			return nil
		},
	}
	set.Flags().StringVar(&kind, "kind", vault.KindLogin, "entry kind: "+strings.Join(vault.Kinds(), ", "))
	set.Flags().StringVar(&rawURL, "url", "", "site or API the entry is for")
	set.Flags().StringArrayVar(&fields, "field", nil, "non-secret field NAME=VALUE, e.g. username=bot (repeatable)")
	set.Flags().StringSliceVar(&secretNames, "secret", nil, "secret field read from stdin or a hidden prompt (repeatable; default: password, token or notes by kind)")
	return set
}

func vaultListCmd(opts *rootOpts) *cobra.Command {
	var asJSON bool
	list := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List entries, their fields and grants (values are never shown)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := opts.client(cmd.Context())
			if err != nil {
				return err
			}
			infos, err := c.ListVault(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), infos)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tKIND\tFIELDS\tGRANTED TO\tURL\tUPDATED")
			for _, in := range infos {
				var grants []string
				for _, g := range in.Grants {
					s := g.Profile
					if g.Project != "" {
						s += "@" + g.Project
					}
					grants = append(grants, s)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", in.Name, in.Kind, strings.Join(in.Fields, ","), orDash(strings.Join(grants, ",")),
					orDash(in.URL), in.UpdatedAt.Local().Format("2006-01-02 15:04"))
			}
			return tw.Flush()
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return list
}

func vaultRmCmd(opts *rootOpts) *cobra.Command {
	var yes bool
	rm := &cobra.Command{
		Use:   "rm NAME",
		Short: "Delete an entry and its grants (its audit rows stay)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				ok, err := confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Delete vault entry "+args[0]+"?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.client(cmd.Context())
			if err != nil {
				return err
			}
			return c.DeleteVault(cmd.Context(), args[0])
		},
	}
	rm.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return rm
}

func vaultGrantCmd(opts *rootOpts, add bool) *cobra.Command {
	var profile, project string
	use, short := "grant", "Let the sessions of a profile read an entry, optionally in one project only"
	if !add {
		use, short = "revoke", "Remove a grant"
	}
	cmd := &cobra.Command{
		Use:   use + " NAME --profile P [--project DIR]",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if profile == "" {
				return errors.New("--profile is required")
			}
			root, err := projectRoot(cmd, project)
			if err != nil {
				return err
			}
			c, err := opts.client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.GrantVault(cmd.Context(), args[0], profile, root, add); err != nil {
				return err
			}
			where := "any project"
			if root != "" {
				where = root
			}
			verb := "granted to"
			if !add {
				verb = "revoked from"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s profile %s (%s)\n", args[0], verb, profile, where)
			return nil
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "agent profile whose sessions may read the entry")
	cmd.Flags().StringVar(&project, "project", "", "repository the grant is limited to (any directory inside it)")
	return cmd
}

// projectRoot resolves --project to the repository root sessions record,
// or "" when the flag is unset.
func projectRoot(cmd *cobra.Command, dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if info, err := session.InspectRepo(cmd.Context(), dir); err == nil {
		return info.Root, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return abs, nil
}

func vaultAuditCmd(opts *rootOpts) *cobra.Command {
	var q apiclient.VaultAuditQuery
	var since time.Duration
	var asJSON bool
	audit := &cobra.Command{
		Use:   "audit [--entry NAME] [--session ID] [--action get|denied|...] [--since 24h]",
		Short: "Show who read or changed vault entries, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if since > 0 {
				q.Since = time.Now().Add(-since)
			}
			c, err := opts.client(cmd.Context())
			if err != nil {
				return err
			}
			rows, err := c.VaultAudit(cmd.Context(), q)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), rows)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "TIME\tACTION\tOUTCOME\tENTRY\tFIELD\tWHO\tPROFILE\tREASON")
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.At.Local().Format("2006-01-02 15:04:05"), r.Action, r.Outcome,
					orDash(r.Entry), orDash(r.Field), orDash(r.Principal), orDash(r.Profile), orDash(r.Reason))
			}
			return tw.Flush()
		},
	}
	audit.Flags().StringVar(&q.Entry, "entry", "", "only this entry")
	audit.Flags().StringVar(&q.Session, "session", "", "only this session id")
	audit.Flags().StringVar(&q.Action, "action", "", "only this action (list, get, set, delete, grant, revoke, denied, desktop_open, desktop_close)")
	audit.Flags().DurationVar(&since, "since", 0, "only rows newer than this, e.g. 24h")
	audit.Flags().IntVar(&q.Limit, "limit", 100, "at most this many rows (max 1000)")
	audit.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return audit
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
