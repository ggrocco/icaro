package computer

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// maxSteps bounds a browser_steps batch (ADR 0054, settled question 2).
const maxSteps = 20

// Step is one step of browser_steps: an action and that tool's
// arguments.
type Step struct {
	Action    string  `json:"action"`
	Ref       string  `json:"ref,omitempty"`
	Button    string  `json:"button,omitempty"`
	Count     int     `json:"count,omitempty"`
	Text      *string `json:"text,omitempty"`
	Submit    bool    `json:"submit,omitempty"`
	Option    string  `json:"option,omitempty"`
	Checked   *bool   `json:"checked,omitempty"`
	Key       string  `json:"key,omitempty"`
	Direction string  `json:"direction,omitempty"`
	URL       string  `json:"url,omitempty"`
	Timeout   int     `json:"timeout,omitempty"`
}

// stepFields are the arguments each step takes, the required ones first.
var stepFields = map[string]struct{ required, optional []string }{
	"click":  {[]string{"ref"}, []string{"button", "count"}},
	"type":   {[]string{"ref", "text"}, []string{"submit"}},
	"select": {[]string{"ref", "option"}, nil},
	"check":  {[]string{"ref", "checked"}, nil},
	"press":  {[]string{"key"}, nil},
	"scroll": {nil, []string{"ref", "direction"}},
	"hover":  {[]string{"ref"}, nil},
	"wait":   {nil, []string{"text", "ref", "url", "timeout"}},
}

// StepActions are the actions a step takes, in the order the schema
// lists them.
var StepActions = []string{"click", "type", "select", "check", "press", "scroll", "hover", "wait"}

// tool is the tool a step stands for, as the browser log names it.
func (s Step) tool() string { return "browser_" + s.Action }

// given lists the arguments a step sets.
func (s Step) given() []string {
	var out []string
	for _, a := range []struct {
		name string
		set  bool
	}{
		{"ref", s.Ref != ""}, {"button", s.Button != ""}, {"count", s.Count != 0}, {"text", s.Text != nil}, {"submit", s.Submit},
		{"option", s.Option != ""}, {"checked", s.Checked != nil}, {"key", s.Key != ""}, {"direction", s.Direction != ""},
		{"url", s.URL != ""}, {"timeout", s.Timeout != 0},
	} {
		if a.set {
			out = append(out, a.name)
		}
	}
	return out
}

// check validates a step as its tool does.
func (s Step) check() error {
	f, ok := stepFields[s.Action]
	if !ok {
		return fmt.Errorf("action is one of %s", strings.Join(StepActions, ", "))
	}
	for _, g := range s.given() {
		if !slices.Contains(f.required, g) && !slices.Contains(f.optional, g) {
			return fmt.Errorf("%s takes %s, not %s", s.Action, strings.Join(append(slices.Clone(f.required), f.optional...), ", "), g)
		}
	}
	for _, r := range f.required {
		if !slices.Contains(s.given(), r) {
			return fmt.Errorf("%s needs %s", s.Action, r)
		}
	}
	var err error
	switch s.Action {
	case "click":
		_, err = s.click()
	case "type":
		err = s.typing().check()
	case "select", "check", "hover":
		_, err = ParseRef(s.Ref)
	case "press":
		_, err = parseKey(s.Key)
	case "scroll":
		err = Scroll{Ref: s.Ref, Direction: s.Direction}.check()
	case "wait":
		err = s.condition().check()
	}
	return err
}

func (s Step) click() (Click, error) {
	return Click{Ref: s.Ref, Button: s.Button, Count: s.Count}.normal()
}

func (s Step) typing() Typing {
	t := Typing{Ref: s.Ref, Submit: s.Submit}
	if s.Text != nil {
		t.Text = *s.Text
	}
	return t
}

func (s Step) condition() Condition {
	c := Condition{Ref: s.Ref, URL: s.URL, Timeout: time.Duration(s.Timeout) * time.Second}
	if s.Text != nil {
		c.Text = *s.Text
	}
	if s.Timeout == 0 {
		c.Timeout = defaultWait
	}
	return c
}

// checkSteps validates a batch before any step runs.
func checkSteps(steps []Step) error {
	if len(steps) == 0 || len(steps) > maxSteps {
		return fmt.Errorf("%w: give 1 to %d steps", ErrBrowserInput, maxSteps)
	}
	for i, s := range steps {
		if err := s.check(); err != nil {
			return fmt.Errorf("%w: step %d: %s", ErrBrowserInput, i+1, strings.TrimPrefix(err.Error(), ErrBrowserInput.Error()+": "))
		}
	}
	return nil
}

// StepOutcome is what one step of a batch did.
type StepOutcome struct {
	N      int
	Step   Step
	Result *ActionResult
	Err    error
	// URL is the page's URL after the step, or before it when it failed.
	URL string
}

// stepsOut is a batch's outcome: each step's, then one snapshot.
type stepsOut struct {
	Steps    []StepOutcome
	Snapshot string
	URL      string
}

// runStep runs one step after checking holds and refreshing what the loop
// knows of the tab: a step after a new document finds its reference
// stale.
func (x *opEnv) runStep(ctx context.Context, s Step) (*ActionResult, error) {
	if err := x.d.b.held(ctx, x.d.id); err != nil {
		return nil, err
	}
	x.refresh(ctx)
	if err := x.ready(ctx, false); err != nil {
		return nil, err
	}
	switch s.Action {
	case "click":
		c, _ := s.click()
		return x.doClick(ctx, c)
	case "type":
		return x.doType(ctx, s.typing())
	case "select":
		return x.doSelect(ctx, s.Ref, s.Option)
	case "check":
		return x.doCheck(ctx, s.Ref, *s.Checked)
	case "press":
		k, _ := parseKey(s.Key)
		return x.doPress(ctx, k)
	case "scroll":
		return x.doScroll(ctx, Scroll{Ref: s.Ref, Direction: s.Direction})
	case "hover":
		return x.doHover(ctx, s.Ref)
	}
	return x.wait(ctx, s.condition())
}

// opSteps runs a batch on one tab (ADR 0054, settled question 2): each
// step with its tool's checks and holds checked before it, stopping at
// the first that fails, then one snapshot. done hears each step as it
// ends, for the browser log.
func opSteps(steps []Step, redact func(string) string, done func(StepOutcome)) func(context.Context, *opEnv) (any, error) {
	return func(ctx context.Context, x *opEnv) (any, error) {
		if err := x.session(ctx); err != nil {
			return nil, err
		}
		defer x.release(ctx)
		out := &stepsOut{URL: x.tab.URL}
		for i, s := range steps {
			res, err := x.runStep(ctx, s)
			o := StepOutcome{N: i + 1, Step: s, Result: res, Err: err, URL: out.URL}
			if res != nil {
				o.URL, out.URL = res.URL, res.URL
			}
			out.Steps = append(out.Steps, o)
			done(o)
			if err != nil {
				break
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		x.refresh(ctx)
		switch err := x.d.b.held(ctx, x.d.id); {
		case err != nil:
			out.Snapshot = "(no snapshot: " + err.Error() + ")\n"
		default:
			snap, err := x.snapshot(ctx, redact)
			if err != nil {
				out.Snapshot = "(no snapshot: " + err.Error() + ")\n"
			} else {
				out.Snapshot, out.URL = snap.Text, snap.URL
			}
		}
		return out, nil
	}
}

// text writes a batch's outcome: a line per step, then the snapshot.
func (o *stepsOut) text(total int) string {
	var b strings.Builder
	for _, s := range o.Steps {
		fmt.Fprintf(&b, "step %d %s", s.N, s.Step.Action)
		if s.Step.Ref != "" {
			b.WriteString(" " + s.Step.Ref)
		}
		if s.Step.Key != "" {
			b.WriteString(" " + s.Step.Key)
		}
		if s.Step.Direction != "" {
			b.WriteString(" " + s.Step.Direction)
		}
		if r := s.Result; r != nil && r.Target != "" {
			b.WriteString(" " + r.Target)
		}
		if s.Err != nil {
			fmt.Fprintf(&b, ": failed: %v\n", s.Err)
			continue
		}
		b.WriteString(": ok")
		if r := s.Result; r != nil {
			if r.Selected != "" {
				fmt.Fprintf(&b, ", selected %q", r.Selected)
			}
			if r.Checked != nil {
				b.WriteString(map[bool]string{true: ", checked", false: ", unchecked"}[*r.Checked])
			}
			if r.Changed {
				b.WriteString(", new page " + r.URL)
			}
			if r.Dialog != "" {
				b.WriteString(", dialog " + r.Dialog)
			}
			for _, d := range r.Downloads {
				fmt.Fprintf(&b, ", download %q started", d)
			}
			if r.FileChooser != "" {
				b.WriteString(", file chooser " + r.FileChooser)
			}
		}
		b.WriteByte('\n')
	}
	if left := total - len(o.Steps); left > 0 {
		fmt.Fprintf(&b, "(%d steps not run)\n", left)
	}
	b.WriteByte('\n')
	b.WriteString(o.Snapshot)
	return b.String()
}
