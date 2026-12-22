package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"icaro/internal/apiclient"

	"github.com/spf13/cobra"
)

func init() { register(newUserCmd) }

func newUserCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "user",
		Short: "Manage user accounts (auth.mode: accounts)",
		Long: "Under auth.mode: accounts the web UI signs in named users, each with a scope\n" +
			"(read, write or admin). A new user gets a single-use enrollment link, valid for\n" +
			"24 hours, where they register a passkey and a TOTP authenticator app and receive\n" +
			"recovery codes. They then sign in with the passkey, or with a one-time code (a\n" +
			"recovery code, or `icaro ui --user NAME`) plus their authenticator code.\n" +
			"With auth.oidc configured, `icaro user link` lets a user sign in at an OpenID\n" +
			"provider such as Okta as well (ADR 0063).\n" +
			"Managing users needs admin scope; the local socket always has it.",
	}
	var asJSON bool
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "print JSON")

	var scope, display string
	add := &cobra.Command{
		Use:   "add NAME [--scope read|write|admin] [--display-name NAME]",
		Short: "Create a user and print their single-use enrollment link",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			out, err := c.CreateUser(cmd.Context(), apiclient.NewUser{Name: args[0], Scope: scope, DisplayName: display})
			if err != nil {
				return err
			}
			return printCreated(cmd, c, out, asJSON, "created")
		},
	}
	add.Flags().StringVar(&scope, "scope", "read", "read, write or admin")
	add.Flags().StringVar(&display, "display-name", "", "the name shown for the user")

	list := &cobra.Command{
		Use:   "list",
		Short: "List users",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			us, err := c.ListUsers(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), us)
			}
			return printUsers(cmd.OutOrStdout(), us)
		},
	}

	var setScope, setDisplay string
	set := &cobra.Command{
		Use:   "set NAME [--scope read|write|admin] [--display-name NAME]",
		Short: "Change a user's scope or display name (a new scope ends their sessions)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var in apiclient.UserUpdate
			if cmd.Flags().Changed("scope") {
				in.Scope = &setScope
			}
			if cmd.Flags().Changed("display-name") {
				in.DisplayName = &setDisplay
			}
			if in.Scope == nil && in.DisplayName == nil {
				return fmt.Errorf("nothing to change: pass --scope or --display-name")
			}
			return userAction(cmd, opts, asJSON, func(c *apiclient.Client) (*apiclient.User, error) {
				return c.UpdateUser(cmd.Context(), args[0], in)
			})
		},
	}
	set.Flags().StringVar(&setScope, "scope", "", "read, write or admin")
	set.Flags().StringVar(&setDisplay, "display-name", "", "the name shown for the user")

	disable := &cobra.Command{
		Use:   "disable NAME",
		Short: "Disable a user and end their sessions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return userAction(cmd, opts, asJSON, func(c *apiclient.Client) (*apiclient.User, error) {
				return c.DisableUser(cmd.Context(), args[0])
			})
		},
	}
	enable := &cobra.Command{
		Use:   "enable NAME",
		Short: "Enable a disabled user (also clears a lockout)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return userAction(cmd, opts, asJSON, func(c *apiclient.Client) (*apiclient.User, error) {
				return c.EnableUser(cmd.Context(), args[0])
			})
		},
	}

	var yesReset bool
	reset := &cobra.Command{
		Use:   "reset NAME",
		Short: "Remove a user's passkeys, TOTP, recovery codes and sessions, and print a new enrollment link",
		Long: "For a user who lost their devices: every passkey, the TOTP authenticator, the\n" +
			"recovery codes and every session are removed, the account goes back to pending,\n" +
			"and a new single-use enrollment link is printed.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yesReset {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Remove every sign-in method of "+args[0]+"?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			out, err := c.ResetUser(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return printCreated(cmd, c, out, asJSON, "reset")
		},
	}
	reset.Flags().BoolVar(&yesReset, "yes", false, "do not ask for confirmation")

	var yesRemove bool
	remove := &cobra.Command{
		Use:   "remove NAME",
		Short: "Delete a user and everything of theirs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yesRemove {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Delete user "+args[0]+"?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.DeleteUser(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted user %s\n", args[0])
			return nil
		},
	}
	remove.Flags().BoolVar(&yesRemove, "yes", false, "do not ask for confirmation")

	var provider, email string
	link := &cobra.Command{
		Use:   "link NAME --provider NAME --email EMAIL",
		Short: "Let a user sign in at an OpenID provider (auth.oidc), as the identity with this email",
		Long: "The first sign-in at the provider whose ID token carries this email, verified,\n" +
			"binds the provider's subject to the user; later sign-ins match the subject. A\n" +
			"sign-in the provider reports without multi-factor authentication also needs the\n" +
			"user's passkey. The user must be enrolled: a pending, disabled or locked account\n" +
			"cannot sign in this way.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return userAction(cmd, opts, asJSON, func(c *apiclient.Client) (*apiclient.User, error) {
				return c.LinkIdentity(cmd.Context(), args[0], provider, email)
			})
		},
	}
	link.Flags().StringVar(&provider, "provider", "", "the provider's name in auth.oidc")
	link.Flags().StringVar(&email, "email", "", "the user's email at the provider")
	_ = link.MarkFlagRequired("provider")
	_ = link.MarkFlagRequired("email")

	var unProvider string
	var yesUnlink bool
	unlink := &cobra.Command{
		Use:   "unlink NAME --provider NAME",
		Short: "Remove a user's link to an OpenID provider and end the sessions it opened",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yesUnlink {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Unlink "+args[0]+" from "+unProvider+"?")
				if err != nil || !ok {
					return err
				}
			}
			return userAction(cmd, opts, asJSON, func(c *apiclient.Client) (*apiclient.User, error) {
				return c.UnlinkIdentity(cmd.Context(), args[0], unProvider)
			})
		},
	}
	unlink.Flags().StringVar(&unProvider, "provider", "", "the provider's name in auth.oidc")
	unlink.Flags().BoolVar(&yesUnlink, "yes", false, "do not ask for confirmation")
	_ = unlink.MarkFlagRequired("provider")

	cmd.AddCommand(add, list, set, disable, enable, reset, remove, link, unlink)
	return cmd
}

func userAction(cmd *cobra.Command, opts *Options, asJSON bool, do func(*apiclient.Client) (*apiclient.User, error)) error {
	c, err := opts.Client(cmd.Context())
	if err != nil {
		return err
	}
	u, err := do(c)
	if err != nil {
		return err
	}
	if asJSON {
		return PrintJSON(cmd.OutOrStdout(), u)
	}
	return printUsers(cmd.OutOrStdout(), []apiclient.User{*u})
}

// printCreated prints an enrollment link. On the local socket it also
// opens the UI listener, so the link works at once.
func printCreated(cmd *cobra.Command, c *apiclient.Client, out *apiclient.UserCreated, asJSON bool, what string) error {
	_, _ = c.UILink(cmd.Context()) // best effort: only the socket may open the listener
	if asJSON {
		return PrintJSON(cmd.OutOrStdout(), out)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s user %s (%s)\n", what, out.User.Name, out.User.Scope)
	fmt.Fprintf(w, "enrollment link (single use, valid for %s):\n%s\n", time.Duration(out.ExpiresIn)*time.Second, out.EnrollURL)
	fmt.Fprintln(w, "Send it to the user over a channel you trust: whoever opens it first enrolls.")
	return nil
}

func printUsers(w io.Writer, us []apiclient.User) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSCOPE\tSTATUS\tPASSKEYS\tTOTP\tRECOVERY\tLINKED\tLAST SIGN-IN")
	for _, u := range us {
		status, last := u.Status, "-"
		if u.LockedUntil != nil {
			status += " (locked until " + u.LockedUntil.Local().Format(time.Kitchen) + ")"
		}
		if u.LastLoginAt != nil {
			last = u.LastLoginAt.Local().Format(time.DateTime)
		}
		totp := "no"
		if u.TOTP {
			totp = "yes"
		}
		linked := "-"
		if len(u.Identities) > 0 {
			ids := make([]string, 0, len(u.Identities))
			for _, id := range u.Identities {
				s := id.Provider + ":" + id.Email
				if !id.Bound {
					s += " (not yet used)"
				}
				ids = append(ids, s)
			}
			linked = strings.Join(ids, ", ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%d\t%s\t%s\n", u.Name, u.Scope, status, u.Passkeys, totp, u.RecoveryCodes, linked, last)
	}
	return tw.Flush()
}
