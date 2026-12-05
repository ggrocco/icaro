package localcmd

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// passwordPrompt returns a Password callback for the master-key file
// fallback; it asks twice when creating.
func passwordPrompt(stderr io.Writer, creating bool) func() (string, error) {
	return func() (string, error) {
		if !host.isTerminal(os.Stdin) {
			return "", nil
		}
		fmt.Fprintln(stderr, "No OS secret store is available; the master key will be kept in a password-protected file.")
		pw, err := host.readSecret("Password: ", stderr)
		if err != nil || !creating || pw == "" {
			return pw, err
		}
		again, err := host.readSecret("Repeat password: ", stderr)
		if err != nil {
			return "", err
		}
		if again != pw {
			return "", errors.New("passwords do not match")
		}
		return pw, nil
	}
}
