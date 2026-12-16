// Command releasemanifest writes a release's release.json (ADR 0060):
// the version and whether a daemon may install it by itself. GoReleaser
// runs it before the build and lists the file in checksums.txt, so the
// release signature covers it.
//
//	go run ./hack/releasemanifest -tag v1.2.3 -out build/release.json
//
// A release is marked requires_manual when its version is listed in
// requires-manual.txt beside this file. Add it there in a pull request
// before tagging, for a release whose migration cannot be rolled back.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// manifest is the file's content. It matches update.Manifest; readers
// ignore fields they do not know, so fields may be added later.
type manifest struct {
	Version        string `json:"version"`
	RequiresManual bool   `json:"requires_manual"`
}

// A release tag: v, semantic version, optional pre-release. GoReleaser
// snapshots also use this shape.
var tagRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "releasemanifest:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("releasemanifest", flag.ContinueOnError)
	tag := fs.String("tag", "", "the release tag, e.g. v1.2.3")
	out := fs.String("out", "", "where to write release.json")
	list := fs.String("manual", filepath.Join("hack", "releasemanifest", "requires-manual.txt"), "versions that must be installed by hand")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !tagRE.MatchString(*tag) {
		return fmt.Errorf("-tag %q is not vMAJOR.MINOR.PATCH[-PRERELEASE]", *tag)
	}
	if *out == "" {
		return errors.New("-out is required")
	}
	manual, err := requiresManual(*list, *tag)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(manifest{Version: *tag, RequiresManual: manual}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s: version %s, requires_manual %t\n", *out, *tag, manual)
	return nil
}

// requiresManual reports whether tag is listed: one version per line,
// blank lines and # comments ignored. Each entry must be a release tag,
// so a typo fails the release instead of silently not matching.
func requiresManual(path, tag string) (bool, error) {
	f, err := os.Open(path) // #nosec G304 -- a path in this repository, given by the release config
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	found := false
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !tagRE.MatchString(line) {
			return false, fmt.Errorf("%s:%d: %q is not a release tag", path, n, line)
		}
		found = found || line == tag
	}
	return found, sc.Err()
}
