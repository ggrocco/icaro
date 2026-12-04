package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"icaro/internal/platform"
)

// IsTerminal reports whether f is a terminal. A character device is not
// enough: stdin redirected from /dev/null is one, and is not interactive.
func IsTerminal(f *os.File) bool { return platform.IsTerminal(f) }

// ReadSecret reads a value without echo when stdin is a terminal, or the
// whole of stdin (trailing newline trimmed) when it is piped.
func ReadSecret(prompt string, stderr io.Writer) (string, error) {
	if !IsTerminal(os.Stdin) {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	fmt.Fprint(stderr, prompt)
	if err := stty("-echo"); err != nil {
		return "", fmt.Errorf("disable echo: %w", err)
	}
	defer func() {
		_ = stty("echo")
		fmt.Fprintln(stderr)
	}()
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func stty(arg string) error {
	cmd := exec.Command("stty", arg) //nolint:gosec // arg is the constant "echo" or "-echo"
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

// Confirm asks a yes/no question; non-interactive callers must pass --yes.
func Confirm(in io.Reader, out io.Writer, question string) (bool, error) {
	if f, ok := in.(*os.File); ok && !IsTerminal(f) {
		return false, errors.New("refusing to change anything without consent in non-interactive mode; pass --yes")
	}
	fmt.Fprintf(out, "%s [y/N] ", question)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}
