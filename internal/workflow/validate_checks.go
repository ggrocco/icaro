package workflow

import (
	"fmt"
	"strings"

	"icaro/internal/expr"
)

// checkChecks validates the workflow's checks block (ADR 0061): the
// integration and its reporter exist, the target covers the reporter's
// required fields and names no other, listed steps exist, and nothing
// reads a secret, since everything is sent to the provider.
func (v *validator) checkChecks() {
	ids := v.s.StepIDs()
	for i, c := range v.s.Checks {
		base := fmt.Sprintf("/checks/%d", i)
		v.checkCheckTemplate(base+"/name", c.Name, RootsCheck)
		expr.WalkTemplates(c.Target, func(ptr, s string) {
			v.checkCheckTemplate(base+"/target"+ptr, s, RootsCheck)
		})
		v.checkCheckTemplate(base+"/summary", c.Summary, RootsCheckSummary)
		v.checkCheckTemplate(base+"/annotations", c.Annotations, RootsCheckSummary)
		if c.Annotations != "" && !expr.Contains(c.Annotations) {
			v.add(base+"/annotations", "annotations must be an expression giving a list", "for example ${{ fromJSON(steps.lint.outputs.annotations) }}")
		}
		for j, id := range c.Steps {
			if contains(ids, id) {
				continue
			}
			msg := fmt.Sprintf("unknown step %q", id)
			if h := expr.Nearest(id, ids); h != "" {
				v.add(fmt.Sprintf("%s/steps/%d", base, j), msg, fmt.Sprintf("did you mean %q?", h))
			} else {
				v.add(fmt.Sprintf("%s/steps/%d", base, j), msg, "known steps: "+strings.Join(ids, ", "))
			}
		}
		v.checkReporter(base, c)
	}
}

func (v *validator) checkReporter(base string, c CheckSpec) {
	cat := v.opts.Catalog
	if cat == nil {
		return
	}
	if !contains(cat.Integrations(), c.Integration) {
		msg := fmt.Sprintf("unknown integration %q", c.Integration)
		if h := expr.Nearest(c.Integration, cat.Integrations()); h != "" {
			v.add(base+"/integration", msg, fmt.Sprintf("did you mean %q?", h))
		} else {
			v.add(base+"/integration", msg)
		}
		return
	}
	info, ok := cat.Reporter(c.Integration, c.Reporter)
	if !ok {
		names := cat.Reporters(c.Integration)
		switch {
		case len(names) == 0:
			v.add(base+"/integration", fmt.Sprintf("integration %s has no checks reporter", c.Integration), "its manifest needs a checks section (ADR 0061)")
		case c.Reporter == "":
			v.add(base+"/reporter", fmt.Sprintf("integration %s has no default reporter", c.Integration), "name one: "+strings.Join(names, ", "))
		default:
			msg := fmt.Sprintf("integration %s has no reporter %q", c.Integration, c.Reporter)
			if h := expr.Nearest(c.Reporter, names); h != "" {
				v.add(base+"/reporter", msg, fmt.Sprintf("did you mean %q?", h))
			} else {
				v.add(base+"/reporter", msg, "reporters: "+strings.Join(names, ", "))
			}
		}
		return
	}
	if c.Annotations != "" && info.Annotations == 0 && info.Fallback == "" {
		v.add(base+"/annotations", fmt.Sprintf("reporter %s.%s sends no annotations", c.Integration, info.Name))
	}
	if c.Rerun && !info.Rerun {
		v.add(base+"/rerun", fmt.Sprintf("reporter %s.%s cannot be asked to rerun", c.Integration, info.Name), "rerun needs GitHub check runs (the github integration's check-runs reporter)")
	}
	fields := sortedKeys(info.Target)
	for _, k := range sortedKeys(c.Target) {
		in, ok := info.Target[k]
		if !ok {
			msg := fmt.Sprintf("reporter %s.%s has no target field %q", c.Integration, info.Name, k)
			if h := expr.Nearest(k, fields); h != "" {
				v.add(base+"/target/"+escape(k), msg, fmt.Sprintf("did you mean %q?", h))
			} else {
				v.add(base+"/target/"+escape(k), msg, "fields: "+strings.Join(fields, ", "))
			}
			continue
		}
		if checkInputType(in.Type, c.Target[k]) != nil {
			v.add(base+"/target/"+escape(k), fmt.Sprintf("target field %q must be of type %s", k, in.Type))
		}
	}
	for _, k := range fields {
		if _, ok := c.Target[k]; !ok && info.Target[k].Required && info.Target[k].Default == nil {
			v.add(base+"/target", fmt.Sprintf("missing target field %q for reporter %s.%s", k, c.Integration, info.Name))
		}
	}
}

// checkCheckTemplate validates one field of a checks block: roots, refs,
// and no secrets.
func (v *validator) checkCheckTemplate(path, s string, roots []string) {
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
			v.add(path, "checks cannot read secrets", "the check's name, target and summary are sent to the provider and stored with the run")
			continue
		}
		if len(r.Path) > 1 && r.Path[0] == "env" && envReadsSecret(v.s.Env[r.Path[1]]) {
			v.add(path, fmt.Sprintf("env.%s reads a secret, which checks cannot send", r.Path[1]), "the check's name, target and summary are sent to the provider and stored with the run")
			continue
		}
		rest = append(rest, r)
	}
	v.checkRefs(path, rest, roots, -1)
}

// envReadsSecret reports whether a workflow env value references secrets.
func envReadsSecret(val string) bool {
	if !expr.Contains(val) {
		return false
	}
	t, err := expr.ParseTemplate(val)
	if err != nil {
		return false
	}
	for _, r := range t.Refs() {
		if len(r.Path) > 0 && r.Path[0] == "secrets" {
			return true
		}
	}
	return false
}

// rerunWarnings flags rerun on a workflow with a step that writes to
// GitHub: anyone who can press Re-run repeats its side effects
// (ADR 0061).
func rerunWarnings(s *Spec, opts Options) Issues {
	var out Issues
	rerun := -1
	for i, c := range s.Checks {
		if c.Rerun {
			rerun = i
			break
		}
	}
	if rerun < 0 || opts.Catalog == nil {
		return out
	}
	for _, st := range s.Steps {
		if !strings.HasPrefix(st.Uses, "github.") {
			continue
		}
		if a, ok := opts.Catalog.Action(st.Uses); ok && a.Writes {
			out = append(out, Issue{
				Path:    fmt.Sprintf("/checks/%d/rerun", rerun),
				Message: fmt.Sprintf("step %s writes to GitHub (%s); anyone who can press Re-run on the pull request repeats it", st.ID, st.Uses),
				Hint:    "keep rerun for workflows whose steps are safe to repeat, or guard the step with when",
			})
		}
	}
	return out
}
