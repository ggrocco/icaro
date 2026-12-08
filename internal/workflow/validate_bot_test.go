package workflow

import (
	"strings"
	"testing"
	"time"
)

const botYAML = `version: 1
name: nightly
triggers: [{type: cron, cron: "0 3 * * *"}]
env: {VENDOR: acme}
steps:
  - id: list
    image: alpine
    outputs: {day: "stdout"}
  - id: reconcile
    needs: [list]
    bot:
      name: billing-bot
      thread: invoices
      message: "Download ${{ env.VENDOR }} invoices for ${{ steps.list.outputs.day }} (run ${{ run.id }})"
    timeout: 2h
    retry: 1
  - id: report
    needs: [reconcile]
    image: alpine
    command: echo "${{ steps.reconcile.outputs.reply }} ${{ steps.reconcile.outputs.status }} ${{ steps.reconcile.outputs.delivery }}"
`

func TestBotStepValid(t *testing.T) {
	spec, issues, err := Parse([]byte(botYAML), Options{Bots: []string{"billing-bot"}, MaxTimeout: time.Hour})
	if err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
	st := spec.Steps[1]
	if st.Kind() != KindBot || !st.Pauses() || st.Bot.Thread != "invoices" {
		t.Fatalf("%s %+v", st.Kind(), st.Bot)
	}
	// A stored version re-parsed by the engine has no bot list.
	if _, issues, _ := Parse([]byte(botYAML), Options{}); len(issues) > 0 {
		t.Fatal(issues)
	}
	if len(Warnings(spec, Options{})) != 0 {
		t.Fatal("a cron workflow has no untrusted input")
	}
	// A message of exactly the limit is accepted.
	at := "version: 1\nname: at-limit\nsteps:\n  - id: ask\n    bot:\n      name: billing-bot\n      message: " + strings.Repeat("x", MaxBotMessage) + "\n"
	if _, issues, err := Parse([]byte(at), Options{Bots: []string{"billing-bot"}}); err != nil || len(issues) > 0 {
		t.Fatalf("%v %v", err, issues)
	}
}

func TestBotStepInvalid(t *testing.T) {
	y := `version: 1
name: bad-bot
triggers: [{type: manual}]
steps:
  - id: early
    image: alpine
  - id: one
    bot:
      name: biling-bot
      thread: daily
      message: "use ${{ secrets.TOKEN }} and ${{ steps.early.outputs.x }}"
    command: echo hi
    env: {A: b}
    input: {a: b}
    outputs: {x: stdout}
    repository: {ref: acme/app}
  - id: two
    bot: {name: other, message: "  "}
  - id: later
    needs: [one]
    image: alpine
    command: echo ${{ steps.one.outputs.replies }}
`
	_, issues, _ := Parse([]byte(y), Options{Bots: []string{"billing-bot"}})
	for _, f := range []string{"command", "env", "input", "outputs", "repository"} {
		mustHave(t, issues, "/steps/1/"+f, f+" is not valid on bot steps", "")
	}
	mustHave(t, issues, "/steps/1/bot/name", `unknown bot "biling-bot"`, `did you mean "billing-bot"?`)
	mustHave(t, issues, "/steps/1/bot/message", "the message cannot read secrets", "own credentials")
	mustHave(t, issues, "/steps/1/bot/message", "steps.early is not an ancestor of step one", `add "early" to needs`)
	mustHave(t, issues, "/steps/2/bot/message", "a bot step needs a message", "")
	mustHave(t, issues, "/steps/2/bot/name", `unknown bot "other"`, "icaro bot create")
	mustHave(t, issues, "/steps/3/command", `step one declares no output "replies"`, "outputs: delivery, reply, status")

	// The schema holds the name's and the thread key's patterns.
	_, issues, _ = Parse([]byte(strings.Replace(y, "name: biling-bot", "name: Billing", 1)), Options{Bots: []string{"billing-bot"}})
	mustHave(t, issues, "/steps/1/bot/name", `does not match`, "")
	_, issues, _ = Parse([]byte(strings.Replace(y, "thread: daily", `thread: "-dash"`, 1)), Options{})
	mustHave(t, issues, "/steps/1/bot/thread", `does not match`, "")
	// Too long a message: the schema counts characters, the inbox bytes.
	long := "version: 1\nname: long-bot\nsteps:\n  - id: aa\n    bot: {name: b, message: " + strings.Repeat("é", MaxBotMessage/2+1) + "}\n"
	_, issues, _ = Parse([]byte(long), Options{})
	mustHave(t, issues, "/steps/0/bot/message", "32770 bytes, over the 32768-byte limit", "")
	_, issues, _ = Parse([]byte("version: 1\nname: bad-template\nsteps:\n  - id: aa\n    bot: {name: b, message: \"${{ steps.\"}\n"), Options{})
	mustHave(t, issues, "/steps/0/bot/message", "invalid expression", "")
	// Two forms at once, and an unknown field.
	_, issues, _ = Parse([]byte("version: 1\nname: two-forms\nsteps:\n  - id: aa\n    bot: {name: b, message: x}\n    wait: 1m\n"), Options{})
	mustHave(t, issues, "/steps/0", "not both", "")
	_, issues, _ = Parse([]byte("version: 1\nname: typo-bot\nsteps:\n  - id: aa\n    bot: {name: b, mesage: x}\n"), Options{})
	mustHave(t, issues, "/steps/0/bot/mesage", `unknown field "mesage"`, `did you mean "message"?`)
	// A bot step's deadline holds no container, so limits.timeout does
	// not cap it; it must still be a duration.
	_, issues, _ = Parse([]byte("version: 1\nname: slow-bot\nsteps:\n  - id: aa\n    bot: {name: b, message: x}\n    timeout: 48h\n"), Options{MaxTimeout: time.Hour})
	if len(issues) > 0 {
		t.Fatal(issues)
	}
	_, issues, _ = Parse([]byte("version: 1\nname: zero-bot\nsteps:\n  - id: aa\n    bot: {name: b, message: x}\n    timeout: 0s\n"), Options{})
	mustHave(t, issues, "/steps/0/timeout", "positive duration", "")
}

func TestBotUntrustedWarning(t *testing.T) {
	y := `version: 1
name: triage
triggers: [{integration: github, event: issues.opened}]
steps:
  - id: tell
    bot: {name: triager, message: "New issue: ${{ trigger.title }}"}
  - id: quiet
    bot: {name: triager, message: "Summarize today's issues"}
  - id: bad
    bot: {name: triager, message: "${{ trigger."}
`
	spec, _, err := Parse([]byte(y), Options{})
	if err != nil {
		t.Fatal(err)
	}
	ws := Warnings(spec, Options{})
	if len(ws) != 1 {
		t.Fatalf("%v", ws)
	}
	mustHave(t, ws, "/steps/0/bot/message", "bot triager acts on it", "untrusted text")
}
