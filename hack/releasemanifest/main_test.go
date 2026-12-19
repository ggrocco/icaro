package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "requires-manual.txt")
	if err := os.WriteFile(list, []byte("# comment\n\nv1.4.0 # the v2 schema\nv2.0.0-rc.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tag    string
		manual bool
	}{{"v1.4.0", true}, {"v2.0.0-rc.1", true}, {"v1.4.1", false}, {"v2.0.0", false}} {
		out := filepath.Join(dir, "build", c.tag, "release.json")
		var stdout bytes.Buffer
		if err := run([]string{"-tag", c.tag, "-out", out, "-manual", list}, &stdout); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if m["version"] != c.tag || m["requires_manual"] != c.manual || len(m) != 2 {
			t.Errorf("%s: %s", c.tag, b)
		}
		if !strings.Contains(stdout.String(), c.tag) {
			t.Error(stdout.String())
		}
	}
}

func TestRunRefuses(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(bad, []byte("v1.4.0\n1.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "release.json")
	cases := map[string][]string{
		"is not vMAJOR":        {"-tag", "1.2.3", "-out", out},
		"-out is required":     {"-tag", "v1.2.3"},
		"bad.txt:2":            {"-tag", "v1.2.3", "-out", out, "-manual", bad},
		"no such file":         {"-tag", "v1.2.3", "-out", out, "-manual", filepath.Join(dir, "missing")},
		"flag provided but no": {"-nope"},
		"not a directory":      {"-tag", "v1.2.3", "-out", filepath.Join(bad, "release.json"), "-manual", filepath.Join(dir, "empty")},
	}
	if err := os.WriteFile(filepath.Join(dir, "empty"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for want, args := range cases {
		err := run(args, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
}

// The checked-in list must parse, or the next release fails.
func TestCheckedInList(t *testing.T) {
	if _, err := requiresManual("requires-manual.txt", "v0.0.0"); err != nil {
		t.Fatal(err)
	}
}
