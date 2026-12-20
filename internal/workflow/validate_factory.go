package workflow

import (
	"fmt"
	"time"
	"unicode/utf8"

	"icaro/internal/expr"
)

// Software factory rules (ADR 0062): concurrency_key, limits and recover.

// RootsConcurrencyKey are the names a concurrency_key may reference: it is
// rendered at enqueue, before any step, and stored with the run.
var RootsConcurrencyKey = []string{"trigger", "env", "workflow"}

// MaxConcurrencyKey is the longest rendered key; a longer one is cut.
const MaxConcurrencyKey = 200

// MaxRecoveries caps recover.max.
const MaxRecoveries = 3

func (v *validator) checkFactory() {
	s := v.s
	if expr.Contains(s.ConcurrencyKey) {
		t, err := expr.ParseTemplate(s.ConcurrencyKey)
		if err != nil {
			v.addExpr("/concurrency_key", "invalid expression: ", err)
		} else {
			rest := t.Refs()[:0:0]
			for _, r := range t.Refs() {
				if len(r.Path) > 0 && r.Path[0] == "secrets" {
					v.add("/concurrency_key", "the concurrency key cannot read secrets", "the key is stored with the run and shown wherever runs are")
					continue
				}
				rest = append(rest, r)
			}
			v.checkRefs("/concurrency_key", rest, RootsConcurrencyKey, -1)
			for _, r := range rest {
				if len(r.Path) >= 2 && r.Path[0] == "env" && !keyEnvOK(v.s.Env[r.Path[1]]) {
					v.add("/concurrency_key", fmt.Sprintf("env.%s reads secrets or run, which the concurrency key cannot", r.Path[1]), "the key is rendered at enqueue, before the run exists, and stored with it; read trigger fields instead")
				}
			}
		}
	}
	if l := s.Limits; l != nil {
		if l.RunsPerKey < 0 || l.RunsPerKey > 1000 {
			v.add("/limits/runs_per_key", "runs_per_key must be between 1 and 1000")
		}
		if l.RunsPerKey > 0 && s.ConcurrencyKey == "" {
			v.add("/limits/runs_per_key", "runs_per_key needs a concurrency_key", "e.g. concurrency_key: ${{ trigger.repo }}#${{ trigger.issue_number }}")
		}
		if l.FinallyTimeout != "" {
			d, err := time.ParseDuration(l.FinallyTimeout)
			switch {
			case err != nil || d <= 0:
				v.add("/limits/finally_timeout", "must be a positive duration such as 90s or 5m")
			case d > MaxFinallyTimeout:
				v.add("/limits/finally_timeout", fmt.Sprintf("exceeds the maximum of %s", MaxFinallyTimeout))
			}
		}
	}
}

// checkRecover validates a step's recover block: where it may be, its
// bounds and its profile. Its prompt is checked with the expressions.
func (v *validator) checkRecover(i int, st *StepSpec) {
	base := v.stepPath(i) + "/recover"
	switch {
	case v.isFinally(i):
		v.add(base, "a finally step cannot recover", "a finally step's failure is reported as it is")
		return
	case st.Kind() != KindImage && st.Kind() != KindUses && st.Kind() != KindAgent:
		v.add(base, fmt.Sprintf("recover is valid on image, uses and agent steps, not on %s steps", st.Kind()))
		return
	}
	if st.Recover.Max < 0 || st.Recover.Max > MaxRecoveries {
		v.add(base+"/max", fmt.Sprintf("max must be between 1 and %d", MaxRecoveries))
	}
	v.checkProfile(base, st.Recover.Profile, "recoveries")
}

// keyEnvOK reports whether a workflow env value can be rendered into a
// concurrency key: it reads only trigger and workflow.
func keyEnvOK(val string) bool {
	if !expr.Contains(val) {
		return true
	}
	t, err := expr.ParseTemplate(val)
	if err != nil {
		return false
	}
	return expr.CheckRoots(t.Refs(), []string{"trigger", "workflow"}) == nil
}

// RenderConcurrencyKey renders a workflow's concurrency key at enqueue
// (ADR 0062): over the trigger, the workflow's name and version, and the
// workflow env values that read only those. The result is cut to
// MaxConcurrencyKey bytes on a character boundary. An unset key is "".
func RenderConcurrencyKey(s *Spec, trigger map[string]any, version int) (string, error) {
	if s.ConcurrencyKey == "" {
		return "", nil
	}
	t, err := expr.ParseTemplate(s.ConcurrencyKey)
	if err != nil {
		return "", fmt.Errorf("concurrency_key: %w", err)
	}
	wf := map[string]any{"name": s.Name, "version": float64(version)}
	env := expr.Env{"trigger": trigger, "workflow": wf}
	vals := map[string]any{}
	for k, val := range s.Env {
		if !keyEnvOK(val) {
			continue
		}
		et, err := expr.ParseTemplate(val)
		if err != nil {
			continue
		}
		if out, err := et.Render(env); err == nil {
			vals[k] = out
		}
	}
	env["env"] = vals
	key, err := t.Render(env)
	if err != nil {
		return "", fmt.Errorf("concurrency_key: %w", err)
	}
	return cutUTF8(key, MaxConcurrencyKey), nil
}

// cutUTF8 cuts s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
