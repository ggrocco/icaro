package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
)

// updateHintEvery is how often the CLI may tell the user about a release.
const updateHintEvery = 24 * time.Hour

// updateHintTimeout bounds the one request the hint makes.
var updateHintTimeout = 2 * time.Second

// updateHint prints one line to stderr when the daemon reports a newer
// release (ADR 0060): at most once a day, only on a terminal, and never
// for a command that prints JSON or was asked to be quiet. It runs only
// after a command that reached the daemon, and never fails it.
func updateHint(cmd *cobra.Command, o *Options, now time.Time) {
	c := o.used
	if c == nil || !console.isTerminal(os.Stderr) || flagOn(cmd, "json") || flagOn(cmd, "quiet") {
		return
	}
	cfg, err := o.ClientConfig()
	if err != nil {
		return
	}
	dir := cfg.Layout().RunDir()
	stamp := filepath.Join(dir, "update-hint")
	if fi, err := os.Stat(stamp); err == nil && now.Sub(fi.ModTime()) < updateHintEvery {
		return
	}
	// Whatever the answer, wait a day before asking again.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		return
	}
	_ = os.Chtimes(stamp, now, now)
	ctx, cancel := context.WithTimeout(cmd.Context(), updateHintTimeout)
	defer cancel()
	st, err := c.UpdateStatus(ctx)
	if err != nil {
		return
	}
	writeUpdateHint(cmd.ErrOrStderr(), st)
}

func writeUpdateHint(w io.Writer, st *apiclient.UpdateStatus) {
	if !st.Available {
		return
	}
	how := "run icaro update --yes"
	switch st.Install.Mode {
	case apiclient.UpdateModePackageManager:
		how = "run " + st.Install.Command
	case apiclient.UpdateModeUnsupported:
		how = st.Install.Reason
	}
	fmt.Fprintf(w, "icaro %s is available (you run %s): %s\n", st.Latest, st.Current, how)
}

func flagOn(cmd *cobra.Command, name string) bool {
	f := cmd.Flags().Lookup(name)
	return f != nil && f.Value.String() == "true"
}
