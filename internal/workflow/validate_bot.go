package workflow

import (
	"fmt"
	"strings"

	"icaro/internal/expr"
)

// Bot steps (ADR 0052) post a message to a bot and wait for its reply.
// The schema holds the name's and the thread key's patterns.

// MaxBotMessage caps a bot step's message in bytes, before and after
// rendering: the inbox's limit on a message. The schema's maxLength
// counts characters.
const MaxBotMessage = 32 << 10

// checkBot validates a bot step's form and, with a bot list, its bot.
func (v *validator) checkBot(i int, st *StepSpec) {
	base := v.stepPath(i)
	for _, f := range []struct {
		set        bool
		path, hint string
	}{
		{st.Command != "", "command", "the bot works in its own container; say what it should do in bot.message"},
		{len(st.Env) > 0, "env", "put the values the bot needs in bot.message"},
		{st.Input != nil, "input", "put the values the bot needs in bot.message"},
		{len(st.Outputs) > 0, "outputs", "a bot step's outputs are reply, status and delivery"},
		{st.Repository != nil, "repository", "the bot works in its own workspace"},
	} {
		if f.set {
			v.add(base+"/"+f.path, fmt.Sprintf("%s is not valid on bot steps", f.path), f.hint)
		}
	}
	b := st.Bot
	if strings.TrimSpace(b.Message) == "" {
		v.add(base+"/bot/message", "a bot step needs a message")
	} else if len(b.Message) > MaxBotMessage {
		v.add(base+"/bot/message", fmt.Sprintf("the message is %d bytes, over the %d-byte limit", len(b.Message), MaxBotMessage))
	}
	if v.opts.Bots == nil || contains(v.opts.Bots, b.Name) {
		return
	}
	msg := fmt.Sprintf("unknown bot %q", b.Name)
	if h := expr.Nearest(b.Name, v.opts.Bots); h != "" {
		v.add(base+"/bot/name", msg, fmt.Sprintf("did you mean %q?", h))
	} else {
		v.add(base+"/bot/name", msg, "create it first (icaro bot create); bot steps name bots that exist")
	}
}

// checkBotMessage validates a bot message's references: the prompt
// roots, with secrets refused by name.
func (v *validator) checkBotMessage(path, s string, step int) {
	if !expr.Contains(s) {
		return
	}
	t, err := expr.ParseTemplate(s)
	if err != nil {
		v.addExpr(path, "invalid expression: ", err)
		return
	}
	rest := t.Refs()[:0:0]
	for _, r := range t.Refs() {
		if len(r.Path) > 0 && r.Path[0] == "secrets" {
			v.add(path, "the message cannot read secrets",
				"the message is stored in the bot's thread, shown and sent to the provider; a bot reaches its own credentials through its profile")
			continue
		}
		rest = append(rest, r)
	}
	v.checkRefs(path, rest, RootsBot, step)
}

// botWarnings flags bot steps whose message carries text from an
// integration trigger, which an outsider may have written. The bot sees
// the message as untrusted text, but it still reads it.
func botWarnings(s *Spec) Issues {
	var out Issues
	for i, st := range s.Steps {
		if st.Bot == nil || !readsTrigger(st.Bot.Message) {
			continue
		}
		out = append(out, Issue{
			Path:    fmt.Sprintf("/steps/%d/bot/message", i),
			Message: fmt.Sprintf("the message includes trigger data from an integration event, which an outsider may have written; bot %s acts on it with its own tools and egress", st.Bot.Name),
			Hint:    "the bot sees the message as untrusted text; pass only what the step needs",
		})
	}
	return out
}

// readsTrigger reports whether template s references trigger.*.
func readsTrigger(s string) bool {
	if !expr.Contains(s) {
		return false
	}
	t, err := expr.ParseTemplate(s)
	if err != nil {
		return false
	}
	for _, r := range t.Refs() {
		if len(r.Path) > 0 && r.Path[0] == "trigger" {
			return true
		}
	}
	return false
}
