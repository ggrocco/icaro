// Package docscheck keeps the documented workflows honest: every workflow
// in examples/ and every docs code block fenced as ```yaml workflow must
// validate and pin each image by digest (Phase 10: "examples use images
// pinned by digest").
package docscheck

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"icaro/internal/integration"
	"icaro/internal/workflow"
)

var (
	imageLine = regexp.MustCompile(`^\s*image:\s*["']?([^"'\s#]+)`)
	pinned    = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
)

type doc struct {
	where string
	src   string
}

func examples(t *testing.T, root string) []doc {
	t.Helper()
	var files []string
	for _, pattern := range []string{"*.yaml", "*/*.yaml"} {
		m, err := filepath.Glob(filepath.Join(root, "examples", pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Fatal("no examples")
	}
	var out []doc
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, doc{where: f, src: string(b)})
	}
	return out
}

// workflowBlocks returns ```yaml workflow fences from the markdown files.
func workflowBlocks(t *testing.T, root string) []doc {
	t.Helper()
	var files []string
	for _, pattern := range []string{"docs/*.md", "README.md"} {
		m, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	var out []doc
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(fh)
		var cur *strings.Builder
		start, n := 0, 0
		for sc.Scan() {
			n++
			line := sc.Text()
			switch {
			case cur == nil && strings.TrimSpace(line) == "```yaml workflow":
				cur, start = &strings.Builder{}, n
			case cur != nil && strings.TrimSpace(line) == "```":
				out = append(out, doc{where: f + ":" + strconv.Itoa(start), src: cur.String()})
				cur = nil
			case cur != nil:
				cur.WriteString(line + "\n")
			}
		}
		_ = fh.Close()
	}
	return out
}

func TestDocumentedWorkflowsValidateAndPinImages(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	docs := append(examples(t, root), workflowBlocks(t, root)...)
	blocks := 0
	// Integration triggers and uses: steps are checked against the
	// integrations shipped in the binary.
	opts := workflow.Options{Catalog: integration.Catalog{R: integration.NewRegistry(t.TempDir(), nil)}}
	// Call steps in examples are checked against the other examples, so a
	// caller and its callee are validated together.
	withCalls := opts
	withCalls.Workflows = newExampleCatalog(t, docs, opts)
	for _, d := range docs {
		o := withCalls
		if strings.Contains(d.where, ".md:") {
			blocks++
			o = opts
		}
		_, issues, err := workflow.Parse([]byte(d.src), o)
		if err != nil {
			t.Errorf("%s: %v", d.where, err)
			continue
		}
		for _, is := range issues {
			t.Errorf("%s: %s", d.where, is.String())
		}
		for _, line := range strings.Split(d.src, "\n") {
			m := imageLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if !pinned.MatchString(m[1]) {
				t.Errorf("%s: image %q is not pinned by digest (use name:tag@sha256:<digest>)", d.where, m[1])
			}
		}
	}
	if blocks == 0 {
		t.Fatal("no ```yaml workflow blocks found in docs; the check would be vacuous")
	}
}

// exampleCatalog resolves call steps against the workflows in examples/.
type exampleCatalog map[string]*workflow.Spec

func (c exampleCatalog) Workflow(name string) (*workflow.Spec, bool) {
	s, ok := c[name]
	return s, ok
}

func (c exampleCatalog) WorkflowNames() []string {
	names := make([]string, 0, len(c))
	for n := range c {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func newExampleCatalog(t *testing.T, docs []doc, opts workflow.Options) exampleCatalog {
	t.Helper()
	c := exampleCatalog{}
	for _, d := range docs {
		if strings.Contains(d.where, ".md:") {
			continue
		}
		s, _, err := workflow.Parse([]byte(d.src), opts)
		if err != nil || s == nil {
			continue // reported by the main loop
		}
		if _, dup := c[s.Name]; dup {
			t.Errorf("%s: two examples are named %q", d.where, s.Name)
		}
		c[s.Name] = s
	}
	return c
}
