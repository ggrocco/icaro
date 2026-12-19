package workflow

import (
	"strings"
	"testing"
)

const checksHead = `
version: 1
name: ci-checks
env:
  LABEL: ci
  TOKEN: "x-${{ secrets.tok }}"
triggers:
  - integration: github
    event: pull_request.opened
steps:
  - id: build
    image: alpine@sha256:0000000000000000000000000000000000000000000000000000000000000000
    command: make
    outputs: { report: stdout }
  - id: test
    image: alpine@sha256:0000000000000000000000000000000000000000000000000000000000000000
    needs: [build]
`

func TestChecksValid(t *testing.T) {
	src := checksHead + `
checks:
  - integration: github
    name: "icaro / ${{ workflow.name }} / ${{ env.LABEL }}"
    target: { repo: "${{ trigger.repo }}", sha: "${{ trigger.branch }}" }
    steps: [build, test]
    summary: "Report:\n\n${{ steps.build.outputs.report }} (run ${{ run.id }})"
  - integration: github
    reporter: statuses
    name: plain
    target: { repo: owner/name, sha: abc123, ref: main }
`
	s, issues := parseT(t, src, Options{Catalog: fakeCatalog{}})
	if len(issues) > 0 {
		t.Fatal(issues)
	}
	if len(s.Checks) != 2 || s.Checks[0].Steps[1] != "test" || s.Checks[1].Target["ref"] != "main" {
		t.Fatalf("%+v", s.Checks)
	}
	// Without a catalog only the integration-independent rules apply.
	if _, issues := parseT(t, src, Options{}); len(issues) > 0 {
		t.Fatal(issues)
	}
}

func TestChecksIssues(t *testing.T) {
	src := checksHead + `
checks:
  - integration: github
    name: "${{ secrets.x }}"
    target: { repo: "${{ trigger.rep }}", shaa: abc, ref: 3 }
    steps: [buld, nope-at-all]
    summary: "${{ steps.tset.outputs.x }} ${{ env.LABLE }} ${{ steps.build.outputs.repport }} ${{ env.TOKEN }}"
  - integration: gitlub
    name: x
    target: {}
  - integration: slack
    name: x
    target: {}
  - integration: github
    reporter: statusses
    name: "${{ steps.build.outputs.report }} ${{ bad"
    target: { repo: r, sha: s }
`
	_, issues := parseT(t, src, Options{Catalog: fakeCatalog{}})
	mustHave(t, issues, "/checks/0/name", "checks cannot read secrets", "sent to the provider")
	mustHave(t, issues, "/checks/0/target/repo", "trigger.rep", "trigger.repo")
	mustHave(t, issues, "/checks/0/target/shaa", `no target field "shaa"`, `did you mean "sha"?`)
	mustHave(t, issues, "/checks/0/target/ref", `target field "ref" must be of type string`, "")
	mustHave(t, issues, "/checks/0/target", `missing target field "sha"`, "")
	mustHave(t, issues, "/checks/0/steps/0", `unknown step "buld"`, `did you mean "build"?`)
	mustHave(t, issues, "/checks/0/steps/1", `unknown step "nope-at-all"`, "known steps: build, test")
	mustHave(t, issues, "/checks/0/summary", "steps.tset: no such step", "steps.test")
	mustHave(t, issues, "/checks/0/summary", "env.LABLE is not a workflow env variable", "env.LABEL")
	mustHave(t, issues, "/checks/0/summary", "repport", "report")
	mustHave(t, issues, "/checks/0/summary", "env.TOKEN reads a secret", "sent to the provider")
	mustHave(t, issues, "/checks/1/integration", `unknown integration "gitlub"`, `did you mean "github"?`)
	mustHave(t, issues, "/checks/2/integration", "integration slack has no checks reporter", "checks section")
	mustHave(t, issues, "/checks/3/reporter", `no reporter "statusses"`, `did you mean "statuses"?`)
	mustHave(t, issues, "/checks/3/name", "invalid expression", "")
}

func TestChecksNameCannotReadSteps(t *testing.T) {
	src := checksHead + `
checks:
  - integration: github
    name: "${{ steps.build.outputs.report }}"
    target: { repo: r, sha: s }
`
	_, issues := parseT(t, src, Options{Catalog: fakeCatalog{}})
	mustHave(t, issues, "/checks/0/name", "steps", "")
}

func TestChecksReporterHints(t *testing.T) {
	cat := reporterCatalog{fakeCatalog{}}
	src := checksHead + `
checks:
  - integration: gitlab
    name: x
    target: { sha: s }
  - integration: gitlab
    reporter: zzzzzzzz
    name: x
    target: { sha: s, wat: 1 }
`
	_, issues := parseT(t, src, Options{Catalog: cat})
	mustHave(t, issues, "/checks/0/reporter", "integration gitlab has no default reporter", "name one: aa, bb")
	mustHave(t, issues, "/checks/1/reporter", `no reporter "zzzzzzzz"`, "reporters: aa, bb")
	if strings.Contains(issues.Error(), "unknown integration") {
		t.Fatal(issues)
	}
	src = checksHead + `
checks:
  - integration: gitlab
    reporter: aa
    name: x
    target: { sha: s, wat: 1 }
  - integration: zzzzzzzz
    name: x
    target: {}
`
	_, issues = parseT(t, src, Options{Catalog: cat})
	mustHave(t, issues, "/checks/0/target/wat", `no target field "wat"`, "fields: sha")
	mustHave(t, issues, "/checks/1/integration", `unknown integration "zzzzzzzz"`, "")
}

func TestChecksSchema(t *testing.T) {
	src := checksHead + `
checks:
  - integration: github
    target: {}
    bogus: 1
`
	_, issues := parseT(t, src, Options{})
	mustHave(t, issues, "/checks/0", "missing required field(s): name", "")
	mustHave(t, issues, "/checks/0/bogus", "unknown field", "")
}

// reporterCatalog adds a gitlab integration with two reporters and no
// default.
type reporterCatalog struct{ fakeCatalog }

func (reporterCatalog) Integrations() []string { return []string{"github", "gitlab", "slack"} }
func (c reporterCatalog) Reporter(integration, name string) (ReporterInfo, bool) {
	if integration != "gitlab" {
		return c.fakeCatalog.Reporter(integration, name)
	}
	if name != "aa" && name != "bb" {
		return ReporterInfo{}, false
	}
	return ReporterInfo{Integration: "gitlab", Name: name, Target: map[string]InputInfo{"sha": {Type: "string", Required: true}}}, true
}
func (c reporterCatalog) Reporters(integration string) []string {
	if integration == "gitlab" {
		return []string{"aa", "bb"}
	}
	return c.fakeCatalog.Reporters(integration)
}
