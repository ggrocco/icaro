package cli

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

func init() { register(newUICmd) }

func newUICmd(opts *Options) *cobra.Command {
	var printOnly bool
	var user string
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open the web UI with a one-time sign-in link (loopback only)",
		Long: "Open the web UI. With auth.mode: token the link carries a one-time sign-in\n" +
			"code. With auth.mode: accounts people sign in as themselves with a passkey;\n" +
			"--user NAME adds a 2-minute login code that, with that user's authenticator\n" +
			"code, signs them in when no passkey is at hand.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return openUIFor(cmd, opts, user, "", printOnly)
		},
	}
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the link instead of opening a browser")
	cmd.Flags().StringVar(&user, "user", "", "under auth.mode accounts: a login code for this user (with their authenticator code)")
	return cmd
}

// openUI prints a sign-in link to the web UI, at the page of the hash
// route fragment when one is given, and opens it unless printOnly.
func openUI(cmd *cobra.Command, opts *Options, fragment string, printOnly bool) error {
	return openUIFor(cmd, opts, "", fragment, printOnly)
}

func openUIFor(cmd *cobra.Command, opts *Options, user, fragment string, printOnly bool) error {
	c, err := opts.Client(cmd.Context())
	if err != nil {
		return err
	}
	out, err := c.UILinkFor(cmd.Context(), user)
	if err != nil {
		return fmt.Errorf("%w (icaro ui talks to the local daemon socket)", err)
	}
	if user != "" && !out.Accounts {
		return fmt.Errorf("--user needs auth.mode: accounts")
	}
	link := out.URL + fragment
	if out.Accounts {
		link = out.URL + strings.TrimPrefix(fragment, "#/")
		switch {
		case out.Trusted:
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n(no sign-in needed: daemon.ui_trust_loopback is on)\n", link)
		case user != "":
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n(single use, valid for %ds; %s also enters their authenticator code)\n", link, out.Expires, user)
		default:
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n(sign in with your passkey)\n", link)
		}
	} else if out.Trusted {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\n(no sign-in needed: daemon.ui_trust_loopback is on)\n", link)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\n(single use, valid for %ds)\n", link, out.Expires)
	}
	if !printOnly {
		_ = console.open(link)
	}
	return nil
}

func openBrowser(url string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	if _, err := exec.LookPath(name); err != nil {
		return err
	}
	return exec.Command(name, url).Start() //nolint:gosec // opens our own loopback URL
}
