package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const factoryYAML = `version: 1
name: plan-issue
triggers: [{type: manual}]
concurrency: queue
concurrency_key: "${{ trigger.repo }}#${{ trigger.issue_number }}"
limits: {runs_per_key: 5, finally_timeout: 2m}
env: {BRANCH: main}
steps:
  - id: fetch
    image: alpine
    outputs: {body: "stdout"}
    recover: {max: 2}
  - id: plan
    needs: [fetch]
    agent:
      prompt: "Plan issue ${{ trigger.issue_number }} on ${{ env.BRANCH }}"
      untrusted:
        issue: "${{ steps.fetch.outputs.body }}"
        title: "${{ trigger.title }}"
    recover:
      profile: coder
      prompt: "Never edit tests. Run ${{ run.id }}."
finally:
  - id: report
    image: alpine
    command: echo "${{ run.status }} ${{ steps.plan.status }} ${{ steps.fetch.outputs.body }}"
  - id: label
    needs: [report]
    when: run.status == 'failed'
    image: alpine
    command: echo "${{ steps.report.status }}"
`

func TestFactorySpecValid(t *testing.T) {
	spec, issues, err := Parse([]byte(factoryYAML), agentOpts)
	if err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
	if spec.RunsPerKey() != 5 || spec.FinallyTimeout() != 2*time.Minute {
		t.Fatalf("%d %s", spec.RunsPerKey(), spec.FinallyTimeout())
	}
	if !spec.IsFinally("label") || spec.IsFinally("plan") || spec.Step("label") == nil || spec.Step("nope") != nil {
		t.Fatal("finally lookup")
	}
	if got := len(spec.AllSteps()); got != 4 {
		t.Fatalf("all steps %d", got)
	}
	if spec.Steps[0].Recover.Recoveries() != 2 || spec.Steps[1].Recover.Recoveries() != 1 || (*RecoverSpec)(nil).Recoveries() != 0 {
		t.Fatal("recoveries")
	}
	req, _ := TriggerFields(spec)
	if !reflect.DeepEqual(req, []string{"issue_number", "repo", "title"}) {
		t.Fatalf("trigger fields %v", req)
	}
	// Untrusted text from the trigger is the intended path: no warning.
	if ws := Warnings(spec, agentOpts); len(ws) != 0 {
		t.Fatal(ws)
	}
	// Defaults.
	bare := &Spec{}
	if bare.RunsPerKey() != 0 || bare.FinallyTimeout() != DefaultFinallyTimeout {
		t.Fatal("defaults")
	}
	bare.Limits = &LimitsSpec{RunsPerKey: 3, FinallyTimeout: "bogus"}
	if bare.RunsPerKey() != 0 || bare.FinallyTimeout() != DefaultFinallyTimeout {
		t.Fatal("runs_per_key without a key, or a bad timeout, is no limit")
	}
}

func TestFactorySpecInvalid(t *testing.T) {
	y := `version: 1
name: bad
triggers: [{type: manual}]
concurrency_key: "${{ secrets.TOKEN }}-${{ steps.aa.outputs.x }}"
steps:
  - id: aa
    image: alpine
    needs: [zz]
  - id: ask
    approval: {}
    recover: {}
  - id: bb
    image: alpine
    command: echo ${{ steps.zz.status }}
  - id: cc
    agent:
      prompt: hi
      untrusted: {ok: "${{ secrets.T }}"}
    recover: {profile: revewer, prompt: "${{ secrets.T }}"}
finally:
  - id: zz
    needs: [aa, a2x]
    approval: {}
  - id: a2x
    image: alpine
    recover: {}
    command: echo ${{ steps.zz.status }}
`
	_, issues, err := Parse([]byte(y), agentOpts)
	if err != nil {
		t.Fatal(err)
	}
	mustHave(t, issues, "/concurrency_key", "cannot read secrets", "stored with the run")
	mustHave(t, issues, "/concurrency_key", "steps", "")
	mustHave(t, issues, "/steps/0/needs/0", `"zz" is a finally step`, "after the main steps")
	mustHave(t, issues, "/steps/1/recover", "not on approval steps", "")
	mustHave(t, issues, "/steps/2/command", "steps.zz is a finally step", "only finally steps")
	mustHave(t, issues, "/steps/3/agent/untrusted/ok", "the prompt cannot read secrets", "")
	mustHave(t, issues, "/steps/3/recover/profile", `profile "revewer" is not listed`, `did you mean "reviewer"?`)
	mustHave(t, issues, "/steps/3/recover/prompt", "the prompt cannot read secrets", "")
	mustHave(t, issues, "/finally/0/needs/0", "may need only finally steps", "steps.aa.status")
	mustHave(t, issues, "/finally/0", "this is a approval step", "cannot pause")
	mustHave(t, issues, "/finally/1/recover", "a finally step cannot recover", "")

	// Limits, bounds and duplicates, on a spec built in Go (the schema
	// would refuse some of these first).
	s := &Spec{Version: 1, Name: "x", Limits: &LimitsSpec{RunsPerKey: 2000, FinallyTimeout: "2h"},
		Steps: []StepSpec{{ID: "aa", Image: "alpine", Recover: &RecoverSpec{Max: 4}}},
		Finally: []StepSpec{
			{ID: "aa", Image: "alpine"},
			{ID: "ff", Image: "alpine", Needs: []string{"ff"}},
			{ID: "gg", Image: "alpine", Needs: []string{"nope"}},
		}}
	s.Steps = append(s.Steps, StepSpec{ID: "ag", Agent: &AgentSpec{Prompt: "hi", Untrusted: map[string]string{"Bad": "x"}}})
	issues = s.Validate(Options{})
	mustHave(t, issues, "/steps/1/agent/untrusted/Bad", "invalid untrusted name", "")
	mustHave(t, issues, "/limits/runs_per_key", "between 1 and 1000", "")
	mustHave(t, issues, "/limits/runs_per_key", "needs a concurrency_key", "")
	mustHave(t, issues, "/limits/finally_timeout", "exceeds the maximum of 1h0m0s", "")
	mustHave(t, issues, "/steps/0/recover/max", "between 1 and 3", "")
	mustHave(t, issues, "/finally/0/id", `duplicate step id "aa" (also used by steps/0)`, "")

	s.Finally = s.Finally[1:]
	issues = s.Validate(Options{})
	mustHave(t, issues, "/finally/0/needs/0", "cannot need itself", "")
	mustHave(t, issues, "/finally/1/needs/0", `unknown step "nope"`, "")

	s.Limits = &LimitsSpec{FinallyTimeout: "soon"}
	s.Finally = []StepSpec{
		{ID: "ff", Image: "alpine", Needs: []string{"gg"}},
		{ID: "gg", Image: "alpine", Needs: []string{"ff"}},
	}
	s.ConcurrencyKey = "${{ trigger."
	issues = s.Validate(Options{})
	mustHave(t, issues, "/limits/finally_timeout", "positive duration", "")
	mustHave(t, issues, "/finally/0/needs", "cycle", "")
	mustHave(t, issues, "/concurrency_key", "invalid expression", "")

	// Recover with agent steps off.
	s = &Spec{Version: 1, Name: "x", Steps: []StepSpec{{ID: "aa", Image: "alpine", Recover: &RecoverSpec{}}}}
	mustHave(t, s.Validate(Options{Agents: &AgentOptions{}}), "/steps/0/recover", "recoveries are off", "agent_profiles")
	// A main step that needs itself still plans the finally graph.
	s = &Spec{Version: 1, Name: "x", Steps: []StepSpec{{ID: "aa", Image: "alpine", Needs: []string{"aa"}}},
		Finally: []StepSpec{{ID: "ff", Image: "alpine", Command: "echo ${{ steps.gg.status }}"}, {ID: "gg", Image: "alpine"}}}
	mustHave(t, s.Validate(Options{}), "/finally/0/command", "steps.gg is not an ancestor of step ff", "")
}

func TestRenderConcurrencyKey(t *testing.T) {
	s := &Spec{Name: "plan", ConcurrencyKey: "${{ env.REPO }}#${{ trigger.n }}@${{ workflow.name }}${{ env.HIDDEN }}",
		Env: map[string]string{"REPO": "${{ trigger.repo }}", "HIDDEN": "${{ secrets.T }}", "BAD": "${{ trigger.", "MISSING": "${{ trigger.none }}"}}
	if _, err := RenderConcurrencyKey(s, map[string]any{"repo": "o/r", "n": float64(7)}, 2); err == nil {
		t.Fatal("env.HIDDEN reads secrets: not in the key's env")
	}
	s.ConcurrencyKey = "${{ env.REPO }}#${{ trigger.n }}@${{ workflow.name }}"
	key, err := RenderConcurrencyKey(s, map[string]any{"repo": "o/r", "n": float64(7)}, 2)
	if err != nil || key != "o/r#7@plan" {
		t.Fatalf("%q %v", key, err)
	}
	s.ConcurrencyKey = "${{ trigger.body }}"
	long := strings.Repeat("é", MaxConcurrencyKey)
	key, _ = RenderConcurrencyKey(s, map[string]any{"body": long}, 1)
	if len(key) != MaxConcurrencyKey || !utf8.ValidString(key) {
		t.Fatalf("%d %v", len(key), utf8.ValidString(key))
	}
	key, _ = RenderConcurrencyKey(s, map[string]any{"body": "x"}, 1)
	if key != "x" {
		t.Fatal(key)
	}
	s.ConcurrencyKey = "${{ trigger."
	if _, err := RenderConcurrencyKey(s, nil, 1); err == nil {
		t.Fatal("bad template")
	}
	if key, err := RenderConcurrencyKey(&Spec{}, nil, 1); key != "" || err != nil {
		t.Fatal("unset")
	}

	// The validator refuses a key over an env value it cannot render.
	y := &Spec{Version: 1, Name: "x", ConcurrencyKey: "${{ env.HIDDEN }}${{ env.RUN }}${{ env.OK }}",
		Env:   map[string]string{"HIDDEN": "${{ secrets.T }}", "RUN": "${{ run.id }}", "OK": "lit"},
		Steps: []StepSpec{{ID: "aa", Image: "alpine"}}}
	issues := y.Validate(Options{})
	mustHave(t, issues, "/concurrency_key", "env.HIDDEN reads secrets or run", "")
	mustHave(t, issues, "/concurrency_key", "env.RUN reads secrets or run", "")
	if len(issues) != 2 {
		t.Fatal(issues)
	}
	if keyEnvOK("${{ trigger.") {
		t.Fatal("bad template")
	}
}
