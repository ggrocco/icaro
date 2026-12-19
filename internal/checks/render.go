package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"icaro/internal/expr"
	"icaro/internal/logs"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

// notRunPrefix marks a step skipped because a need did not succeed (the
// engine's error for it), as opposed to one skipped by its own when.
const notRunPrefix = "not run: "

// ensure records a run's checks the first time it is seen, rendering
// each check's name and target once; a check that cannot report is
// recorded with the reason.
func (r *Reporter) ensure(ctx context.Context, run *store.Run, spec *workflow.Spec) ([]*store.RunCheck, error) {
	rows, err := r.o.Store.ListRunChecks(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	want := 0
	for _, c := range spec.Checks {
		want += 1 + len(c.Steps)
	}
	if len(rows) >= want {
		return rows, nil
	}
	env := baseEnv(run, spec)
	var out []*store.RunCheck
	for i, c := range spec.Checks {
		row := &store.RunCheck{Idx: i, Integration: c.Integration, Reporter: c.Reporter, ExternalID: "icaro:" + run.ID}
		name, target, reporter, off, note := r.render(ctx, c, env)
		row.Name, row.Reporter, row.OffReason, row.Note = name, reporter, off, note
		if b, err := json.Marshal(target); err == nil {
			row.TargetJSON = string(b)
		}
		out = append(out, row)
		for _, id := range c.Steps {
			st := *row
			st.StepID, st.Name, st.ExternalID = id, name+" / "+id, row.ExternalID+":"+id
			out = append(out, &st)
		}
	}
	return r.o.Store.EnsureRunChecks(ctx, run.ID, out)
}

// render renders a check's name and target, picks its reporter (the
// fallback when the named one's credentials are missing), and says why it
// cannot report when it cannot.
func (r *Reporter) render(ctx context.Context, c workflow.CheckSpec, env expr.Env) (name string, target map[string]any, reporter, off, note string) {
	reporter = c.Reporter
	name, err := expr.RenderString(c.Name, env)
	if err != nil {
		return c.Name, nil, reporter, "name: " + err.Error(), ""
	}
	info, ok := r.o.Catalog.Reporter(c.Integration, c.Reporter)
	if !ok {
		return name, nil, reporter, fmt.Sprintf("integration %s has no reporter %q", c.Integration, c.Reporter), ""
	}
	reporter = info.Name
	if picked, why, err := r.o.Publisher.PickReporter(ctx, c.Integration, info.Name); err != nil {
		r.log.Warn("pick reporter", "integration", c.Integration, "reporter", info.Name, "err", err)
	} else if picked != info.Name {
		if fb, ok := r.o.Catalog.Reporter(c.Integration, picked); ok {
			info, reporter, note = fb, picked, why
		}
	}
	target = map[string]any{}
	for k, v := range c.Target {
		if _, ok := info.Target[k]; !ok {
			continue // a field of the reporter the fallback replaced
		}
		val, err := expr.EvalValue(v, env)
		if err != nil {
			return name, nil, reporter, fmt.Sprintf("target %s: %s", k, err), note
		}
		target[k] = val
	}
	for _, k := range sortedKeys(info.Target) {
		in := info.Target[k]
		if v, ok := target[k]; (!ok || v == nil || v == "") && in.Default != nil {
			target[k] = in.Default
		}
		if v := target[k]; in.Required && (v == nil || v == "") {
			return name, target, reporter, fmt.Sprintf("target %s renders empty", k), note
		}
	}
	return name, target, reporter, "", note
}

// annotations renders a finished run's annotations for its own check,
// when its reporter takes them, and says what was dropped.
func (r *Reporter) annotations(run *store.Run, spec *workflow.Spec, c *store.RunCheck, steps []*store.StepRun) ([]map[string]any, []string) {
	src := spec.Checks[c.Idx].Annotations
	if src == "" {
		return nil, nil
	}
	info, ok := r.o.Catalog.Reporter(c.Integration, c.Reporter)
	if !ok || info.Annotations == 0 {
		return nil, []string{fmt.Sprintf("all: reporter %s.%s sends no annotations", c.Integration, c.Reporter)}
	}
	env := baseEnv(run, spec)
	env["steps"] = stepsEnv(steps)
	v, err := expr.EvalValue(src, env)
	if err != nil {
		// A step that did not run yields nothing (ADR 0061).
		return nil, nil
	}
	kept, dropped := DecodeAnnotations(v)
	if len(kept) > info.Annotations {
		dropped = append(dropped, fmt.Sprintf("%d past the reporter's maximum of %d", len(kept)-info.Annotations, info.Annotations))
		kept = kept[:info.Annotations]
	}
	return kept, dropped
}

// droppedNote is the summary's account of annotations that were not sent.
func droppedNote(dropped []string) string {
	const shown = 10
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n\n<details><summary>%d annotation note(s): some annotations were not sent</summary>\n\n", len(dropped))
	for i, d := range dropped {
		if i == shown {
			fmt.Fprintf(&sb, "- and %d more\n", len(dropped)-shown)
			break
		}
		fmt.Fprintf(&sb, "- %s\n", d)
	}
	sb.WriteString("\n</details>\n")
	return sb.String()
}

// redactAnnotations removes secret values from annotations' text.
func redactAnnotations(list []map[string]any, secrets []string) {
	for _, a := range list {
		for _, k := range []string{"path", "title", "message"} {
			if s, ok := a[k].(string); ok {
				a[k] = logs.RedactString(s, secrets)
			}
		}
	}
}

// baseEnv is what a check's name and target may read: the run's trigger
// payload, its workflow env (entries that need a secret are left out),
// run and workflow.
func baseEnv(run *store.Run, spec *workflow.Spec) expr.Env {
	trigger := map[string]any{}
	_ = json.Unmarshal([]byte(run.TriggerJSON), &trigger)
	env := expr.Env{
		"trigger":  trigger,
		"run":      map[string]any{"id": run.ID, "attempt": float64(1), "trigger": run.TriggerKind, "workflow": run.WorkflowName},
		"workflow": map[string]any{"name": run.WorkflowName, "version": float64(run.WorkflowVersion)},
		// An env entry that reads a secret fails to render and is left
		// out: nothing a check sends may carry one.
		"secrets": map[string]any{},
		"env":     map[string]any{},
	}
	vars := map[string]any{}
	for k, v := range spec.Env {
		if out, err := expr.RenderString(v, env); err == nil {
			vars[k] = out
		}
	}
	env["env"] = vars
	delete(env, "secrets")
	return env
}

// stateOf is the state a check should show now.
func stateOf(run *store.Run, c *store.RunCheck, steps map[string]*store.StepRun) string {
	done := runDone(run.Status)
	if c.StepID == "" {
		switch run.Status {
		case store.RunQueued:
			return store.CheckQueued
		case store.RunWaiting:
			return store.CheckWaiting
		case store.RunSucceeded:
			return store.CheckSucceeded
		case store.RunFailed:
			return store.CheckFailed
		case store.RunCancelled:
			return store.CheckCancelled
		}
		return store.CheckRunning
	}
	st, ok := steps[c.StepID]
	if !ok {
		if done {
			return store.CheckCancelled
		}
		return store.CheckQueued
	}
	var s string
	switch st.Status {
	case store.StepRunning:
		s = store.CheckRunning
	case store.StepWaiting:
		s = store.CheckWaiting
	case store.StepSucceeded:
		s = store.CheckSucceeded
	case store.StepFailed:
		s = store.CheckFailed
	case store.StepCancelled:
		s = store.CheckCancelled
	case store.StepSkipped:
		if strings.HasPrefix(st.Error, notRunPrefix) {
			s = store.CheckCancelled
		} else {
			s = store.CheckSkipped
		}
	default:
		s = store.CheckQueued
	}
	if done && !store.CheckDone(s) {
		return store.CheckCancelled
	}
	return s
}

func runDone(status string) bool {
	return status == store.RunSucceeded || status == store.RunFailed || status == store.RunCancelled
}

// runText is the run's check title and summary: the state in words, a
// table of the steps and, once the run ended, the workflow's summary.
func runText(run *store.Run, spec *workflow.Spec, c *store.RunCheck, state string, steps []*store.StepRun, secrets []string) (string, string) {
	var title string
	switch state {
	case store.CheckQueued:
		title = "Queued"
	case store.CheckWaiting:
		var ids []string
		for _, st := range steps {
			if st.Status == store.StepWaiting {
				ids = append(ids, st.StepID)
			}
		}
		title = "Waiting"
		if len(ids) > 0 {
			title += " on " + strings.Join(ids, ", ")
		}
	case store.CheckSucceeded:
		title = "Succeeded"
	case store.CheckCancelled:
		title = "Cancelled"
	case store.CheckFailed:
		title = "Failed"
		for _, st := range steps {
			if st.Status == store.StepFailed {
				title = "Failed at " + st.StepID
				break
			}
		}
	default:
		n := 0
		for _, st := range steps {
			if finished(st.Status) {
				n++
			}
		}
		title = fmt.Sprintf("Running (%d of %d steps done)", n, len(steps))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "**%s** run `%s`: %s\n\n", run.WorkflowName, run.ID, title)
	sb.WriteString("| Step | Status | Duration | Attempts |\n|---|---|---|---|\n")
	for _, st := range steps {
		fmt.Fprintf(&sb, "| `%s` | %s | %s | %d |\n", st.StepID, st.Status, duration(st.StartedAt, st.FinishedAt), st.Attempt)
	}
	if run.Error != "" && state == store.CheckFailed {
		fmt.Fprintf(&sb, "\n%s\n", firstLine(run.Error))
	}
	if store.CheckDone(state) && spec.Checks[c.Idx].Summary != "" {
		sb.WriteString("\n")
		sb.WriteString(renderSummary(spec.Checks[c.Idx].Summary, run, spec, steps))
		sb.WriteString("\n")
	}
	return logs.RedactString(title, secrets), logs.RedactString(sb.String(), secrets)
}

// renderSummary renders the workflow's summary over its steps; a step
// that did not run renders as nothing (ADR 0061).
func renderSummary(src string, run *store.Run, spec *workflow.Spec, steps []*store.StepRun) string {
	t, err := expr.ParseTemplate(src)
	if err != nil {
		return "_The summary could not be rendered: " + err.Error() + "_"
	}
	env := baseEnv(run, spec)
	env["steps"] = stepsEnv(steps)
	out, err := t.RenderLenient(env)
	if err != nil {
		return "_The summary could not be rendered: " + err.Error() + "_"
	}
	return out
}

// stepsEnv is steps.* for a summary or annotations: each step's status
// and outputs.
func stepsEnv(steps []*store.StepRun) map[string]any {
	env := map[string]any{}
	for _, st := range steps {
		outputs := map[string]any{}
		_ = json.Unmarshal([]byte(st.OutputsJSON), &outputs)
		env[st.StepID] = map[string]any{"status": st.Status, "outputs": outputs}
	}
	return env
}

// stepText is a step's check title and summary.
func stepText(st *store.StepRun, state string, secrets []string) (string, string) {
	title := map[string]string{
		store.CheckQueued: "Queued", store.CheckRunning: "Running", store.CheckWaiting: "Waiting",
		store.CheckSucceeded: "Succeeded", store.CheckFailed: "Failed", store.CheckCancelled: "Cancelled", store.CheckSkipped: "Skipped",
	}[state]
	if st == nil {
		return title, ""
	}
	switch {
	case state == store.CheckRunning && st.Attempt > 1:
		title = fmt.Sprintf("Running (attempt %d)", st.Attempt)
	case state == store.CheckFailed && st.Error != "":
		title = "Failed: " + firstLine(st.Error)
	case state == store.CheckCancelled && strings.HasPrefix(st.Error, notRunPrefix):
		title = "Not run: " + strings.TrimPrefix(firstLine(st.Error), notRunPrefix)
	}
	summary := fmt.Sprintf("Step `%s`: %s, %s, attempt %d.", st.StepID, st.Status, duration(st.StartedAt, st.FinishedAt), st.Attempt)
	if st.Error != "" {
		summary += "\n\n" + st.Error
	}
	return logs.RedactString(title, secrets), logs.RedactString(summary, secrets)
}

func finished(status string) bool {
	switch status {
	case store.StepSucceeded, store.StepFailed, store.StepSkipped, store.StepCancelled:
		return true
	}
	return false
}

func duration(start, end *time.Time) string {
	if start == nil {
		return "–"
	}
	if end == nil {
		return "running"
	}
	return end.Sub(*start).Round(time.Second).String()
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func decodeTarget(s string) map[string]any {
	out := map[string]any{}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
