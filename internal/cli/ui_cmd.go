package cli

import (
	"fmt"
	"net/http"
	"os/exec"
	"runtime"

	"github.com/spf13/cobra"
)

func init() { register(newUICmd) }

func newUICmd(opts *rootOpts) *cobra.Command {
	var printOnly bool
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open the web UI with a one-time sign-in link (loopback only)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return openUI(cmd, opts, "", printOnly)
		},
	}
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the link instead of opening a browser")
	return cmd
}

// openUI prints a sign-in link to the web UI, at the page of the hash
// route fragment when one is given, and opens it unless printOnly.
func openUI(cmd *cobra.Command, opts *rootOpts, fragment string, printOnly bool) error {
	c, err := opts.client(cmd.Context())
	if err != nil {
		return err
	}
	var out struct {
		URL     string `json:"url"`
		Expires int    `json:"expires_in_seconds"`
		Trusted bool   `json:"trusted"`
	}
	if err := c.Do(cmd.Context(), http.MethodPost, "/api/v1/ui/link", nil, &out); err != nil {
		return fmt.Errorf("%w (icaro ui talks to the local daemon socket)", err)
	}
	link := out.URL + fragment
	if out.Trusted {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\n(no sign-in needed: daemon.ui_trust_loopback is on)\n", link)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\n(single use, valid for %ds)\n", link, out.Expires)
	}
	if !printOnly {
		_ = openBrowser(link)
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
