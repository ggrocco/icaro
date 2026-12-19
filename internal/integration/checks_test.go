package integration

import (
	"context"
	"strings"
	"testing"
)

const reporterBase = `
version: 1
name: forge
hosts: [api.forge.dev]
actions:
  set-status:
    inputs:
      repo: { type: string, required: true }
      state: { type: string, required: true }
      label: { type: string, default: icaro }
      url: { type: string }
    request: { method: POST, url: "https://api.forge.dev/s/${{ input.repo }}", body: { json: { state: "${{ input.state }}", url: "${{ input.url }}" } } }
    outputs: { id: "${{ response.body.id }}" }
  patch-status:
    inputs:
      id: { type: number, required: true }
      state: { type: string, required: true }
    request: { method: PATCH, url: "https://api.forge.dev/s/${{ input.id }}", body: { json: { state: "${{ input.state }}" } } }
`

const reporterStates = `
    states: { queued: q, running: r, waiting: r, succeeded: s, failed: f, cancelled: c, skipped: k }
`

func TestReporterValid(t *testing.T) {
	src := reporterBase + `
checks:
  status:
    target: { repo: { type: string, required: true }, branch: { type: string, default: main } }
    create: set-status
    inputs: { repo: "${{ check.target.repo }}", state: "${{ check.state }}", label: "${{ check.name }} / ${{ check.target.branch }}", url: "${{ check.details_url }}" }
    limits: { title: 140 }
    ignore: "error.status == 400 && contains(error.message, 'again')"
` + reporterStates
	m, issues, err := Parse([]byte(src))
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	name, r, ok := m.reporter("")
	if !ok || name != "status" || r.Create != "set-status" || r.Limits.Title != 140 {
		t.Fatalf("%q %+v %v", name, r, ok)
	}
	if _, _, ok := m.reporter("nope"); ok {
		t.Fatal("unknown reporter resolved")
	}
}

func TestReporterIssues(t *testing.T) {
	src := reporterBase + `
checks:
  one:
    default: true
    target: { repo: { type: string, required: true }, n: { type: number, default: x } }
    create: set-stat
    update: patch-status
    inputs: { repo: "${{ check.target.rep }}", state: "${{ check.stat }}", extra: "${{ check.name }}", label: "${{ input.x }}" }
    ignore: "response.status == 1"
` + reporterStates + `
  two:
    default: true
    target: {}
    create: set-status
    inputs: { repo: "${{ check.id }}" }
` + reporterStates
	_, issues, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	got := issues.Error()
	for _, want := range []string{
		`/checks: only one reporter may be the default, not one, two`,
		`/checks/one/create: unknown action "set-stat" (hint: did you mean "set-status"?)`,
		`/checks/one/inputs: action patch-status needs input "id"`,
		`/checks/one/inputs/extra: no action of the reporter (patch-status) has input "extra"`,
		`/checks/one/inputs/label: unknown name "input" (available: check)`,
		`/checks/one/ignore: unknown name "response" (available: error)`,
		`/checks/one/inputs/repo: check.target.rep is not a declared target field (hint: did you mean check.target.repo?)`,
		`/checks/one/inputs/state: check.stat is not a check field (hint: did you mean check.state?)`,
		`/checks/one/target/n/default: default does not match type number`,
		`/checks/two/inputs: action set-status needs input "state"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, strings.ReplaceAll(got, "; ", "\n"))
		}
	}
}

func TestReporterNeedsADefaultAmongSeveral(t *testing.T) {
	one := `
    target: { repo: { type: string, required: true } }
    create: set-status
    inputs: { repo: "${{ check.target.repo }}", state: "${{ check.state }}" }
` + reporterStates
	src := reporterBase + "checks:\n  aa:" + one + "  bb:" + one
	m, issues, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Path != "/checks" || !strings.Contains(issues[0].Message, "mark one default") {
		t.Fatal(issues)
	}
	if _, _, ok := m.reporter(""); ok {
		t.Fatal("no default reporter among several")
	}
	if n, _, ok := m.reporter("bb"); !ok || n != "bb" {
		t.Fatal("named reporter")
	}
}

func TestReporterSchema(t *testing.T) {
	src := reporterBase + `
checks:
  status:
    target: {}
    create: set-status
    inputs: {}
    states: { queued: q }
    limits: { title: 0 }
`
	_, issues, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	got := issues.Error()
	for _, want := range []string{"/checks/status/states: missing required field(s): running", "/checks/status/limits/title"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestBuiltinReporters(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil)
	if err := r.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap := r.Snapshot()
	gl, ok := snap.Reporter("gitlab", "")
	if !ok || gl.Name != "statuses" || !gl.Default || !gl.Target["sha"].Required || gl.Rerun || gl.Fallback != "" {
		t.Fatalf("gitlab: %+v %v", gl, ok)
	}
	if got := snap.Reporters("gitlab"); len(got) != 1 || got[0] != "statuses" {
		t.Fatal(got)
	}
	gh, ok := snap.Reporter("github", "")
	if !ok || gh.Name != "check-runs" || !gh.Default || gh.Fallback != "statuses" || gh.Annotations != 1000 || !gh.Rerun || !gh.Target["sha"].Required {
		t.Fatalf("github: %+v %v", gh, ok)
	}
	if st, ok := snap.Reporter("github", "statuses"); !ok || st.Default || st.Rerun || st.Annotations != 0 {
		t.Fatalf("github statuses: %+v", st)
	}
	if got := snap.Reporters("github"); len(got) != 2 || got[0] != "check-runs" || got[1] != "statuses" {
		t.Fatal(got)
	}
	if a, ok := snap.Action("github.create-check-run"); !ok || !a.Writes {
		t.Fatalf("create-check-run writes: %+v", a)
	}
	if _, ok := snap.Reporter("slack", ""); ok {
		t.Fatal("slack has no reporter")
	}
	if _, ok := snap.Reporter("nope", ""); ok || snap.Reporters("nope") != nil {
		t.Fatal("unknown integration")
	}
	c := Catalog{R: r}
	if info, ok := c.Reporter("gitlab", "statuses"); !ok || info.Integration != "gitlab" {
		t.Fatal(info)
	}
	if got := c.Reporters("gitlab"); len(got) != 1 {
		t.Fatal(got)
	}
}
