package memory

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"icaro/internal/store"
)

// storedRows is everything ingest stored for a project, as stored (query
// results truncate bodies), one row per line.
func storedRows(t *testing.T, e *Engine, project string) string {
	t.Helper()
	rows, err := e.db.ListMemories(context.Background(), store.MemoryFilter{ProjectID: project, Now: e.now(), IncludeSuperseded: true, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, r := range rows {
		sb.WriteString(r.Kind + " " + r.Source + ": " + r.Title + "\n" + r.Body + "\n" + r.Metadata + "\n")
	}
	return sb.String()
}

func symbolLine(t *testing.T, e *Engine, project, name string) int {
	t.Helper()
	rows, err := e.db.ListMemories(context.Background(), store.MemoryFilter{ProjectID: project, Now: e.now(), Kinds: []string{KindSymbol}, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Title == name {
			return r.SourceLine
		}
	}
	t.Fatalf("no symbol %s", name)
	return 0
}

// Regression: ingest redacted token formats and secret-named values but
// not the values in the secret store, so a stored secret written into a
// tracked file under an innocuous name (a README, a doc comment, an ADR,
// a commit message) reached shared memory verbatim. Known values are now
// stripped from what ingest reads, and a secret added after a file was
// indexed re-indexes that file and only that file.
func TestIngestRedactsKnownSecrets(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	// A multi-line stored secret (a certificate, say).
	const cert = "line-one-of-a-cert\nline-two-of-a-cert"
	engines(t, func(t *testing.T, e *Engine) {
		ctx := context.Background()
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"README.md":           "Connect with " + storedSecret + " on staging.\n",
			"docs/adr/0001-db.md": "# ADR 0001 — Use " + storedSecret + "\n\n**Status:** Accepted\n\nThe database uses " + storedSecret + ".\n",
			"db/conn.go":          "package db\n\nconst cert = `" + cert + "`\n\n// Open dials with " + storedSecret + ".\nfunc Open() {}\n",
			// The value straddles the 2048-byte file snippet.
			"notes.txt": strings.Repeat("x", 2040) + storedSecret + "\n",
			"clean.md":  "nothing to hide\n",
		})
		gitInit(t, root)
		writeFiles(t, root, map[string]string{"staging.md": "staging notes\n"})
		runGit(t, root, "add", "-A")
		runGit(t, root, "commit", "-q", "-m", "Point staging at "+storedSecret+"\n\nIt replaces the old one: "+storedSecret)
		pid, err := ProjectIDForPath(root)
		if err != nil {
			t.Fatal(err)
		}
		scope := Scope{ProjectID: pid, Origin: OriginIngest}

		// Before the value is a stored secret, nothing marks it as one.
		if _, err := e.Ingest(ctx, scope, root, IngestOptions{}); err != nil {
			t.Fatal(err)
		}
		if text := storedRows(t, e, pid); !strings.Contains(text, storedSecret) || !strings.Contains(text, "line-one-of-a-cert") {
			t.Fatalf("setup: the values must be indexed while unknown:\n%s", text)
		}
		openLine := symbolLine(t, e, pid, "db.Open")

		// Once it is, the files and the commit that hold it are re-indexed
		// without it; the others stay unchanged.
		e.SetSecrets(knownSecrets{values: []string{storedSecret, cert}})
		rep, err := e.Ingest(ctx, scope, root, IngestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Files != 4 || rep.Unchanged != 2 || rep.Commits != 1 {
			t.Fatalf("only the files and commit holding a known value must be re-indexed: %+v", rep)
		}
		text := storedRows(t, e, pid)
		for _, leak := range []string{"pr0d-db", "line-one-of-a-cert", "line-two-of-a-cert"} {
			if strings.Contains(text, leak) {
				t.Errorf("%q is stored:\n%s", leak, text)
			}
		}
		for _, want := range []string{"Connect with *** on staging.", "ADR 0001 — Use ***", "Open dials with ***.", "Point staging at ***", "nothing to hide"} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q:\n%s", want, text)
			}
		}
		if got := symbolLine(t, e, pid, "db.Open"); got != openLine {
			t.Errorf("a multi-line secret moved the symbol from line %d to %d", openLine, got)
		}
		// Ingesting again changes nothing.
		if rep, err := e.Ingest(ctx, scope, root, IngestOptions{}); err != nil || rep.Files != 0 || rep.Unchanged != 6 || rep.Commits != 0 {
			t.Fatalf("second ingest with the same secrets: %+v %v", rep, err)
		}

		// Redaction follows the secret store: a value removed from it is
		// indexed again.
		e.SetSecrets(knownSecrets{})
		if rep, err := e.Ingest(ctx, scope, root, IngestOptions{}); err != nil || rep.Files != 4 || rep.Commits != 1 {
			t.Fatalf("after removing the secrets: %+v %v", rep, err)
		}
		if !strings.Contains(storedRows(t, e, pid), storedSecret) {
			t.Fatal("a value no longer in the secret store must be indexed")
		}
	})
}

// Like a write, an ingest that cannot read the secret store stores
// nothing.
func TestIngestFailsClosedWithoutSecrets(t *testing.T) {
	engines(t, func(t *testing.T, e *Engine) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"README.md": "hello\n"})
		boom := errors.New("secret store locked")
		e.SetSecrets(knownSecrets{err: boom})
		scope := Scope{ProjectID: "p-locked", Origin: OriginIngest}
		if _, err := e.Ingest(context.Background(), scope, root, IngestOptions{Commits: -1}); !errors.Is(err, boom) {
			t.Fatalf("ingest without the secret store: %v", err)
		}
		if text := storedRows(t, e, "p-locked"); text != "" {
			t.Fatalf("stored:\n%s", text)
		}
	})
}

func TestStripKnown(t *testing.T) {
	// Longest first, so a value inside another is not left half-replaced;
	// values shorter than the redactor's minimum are ignored; a value's
	// newlines are kept so line numbers after it do not move.
	k := newKnownValues([]string{"abcdef123", "abcdef123456", "abc", "two\nlines", "abcdef123"})
	for in, want := range map[string]string{
		"x abcdef123456 y abcdef123 z": "x *** y *** z",
		"abc stays":                    "abc stays",
		"a two\nlines b\nc":            "a ***\n b\nc",
		"none":                         "none",
	} {
		if got := string(k.strip([]byte(in))); got != want {
			t.Errorf("strip(%q) = %q, want %q", in, got, want)
		}
		if got := k.stripString(in); got != want {
			t.Errorf("stripString(%q) = %q, want %q", in, got, want)
		}
	}
	if b := []byte("none"); &k.strip(b)[0] != &b[0] {
		t.Error("strip must not copy content that holds no value")
	}
	var none knownValues
	if got := none.stripString("abcdef123"); got != "abcdef123" {
		t.Errorf("no known values: %q", got)
	}
}
