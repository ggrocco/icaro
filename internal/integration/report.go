package integration

import (
	"context"
	"errors"
	"fmt"

	"icaro/internal/expr"
)

// CheckReport is one report of a commit check (ADR 0060): what the daemon
// knows about it, exposed to the reporter's inputs as check.*.
type CheckReport struct {
	Integration string
	Reporter    string
	Name        string
	// Step is the step id of a step's check, "" for the run's own.
	Step string
	// State is one of the check states (CheckQueued, ...).
	State   string
	Title   string
	Summary string
	// DetailsURL links to the run; "" leaves it out.
	DetailsURL string
	ExternalID string
	// ID is the provider's id from an earlier create; "" before.
	ID     string
	Target map[string]any
}

// Report sends one report through an integration's reporter: the create
// action the first time (or every time without update), update once the
// check has an id. It returns the check's id when the action gives one.
// An error the reporter's ignore condition matches counts as sent.
func (e *Executor) Report(ctx context.Context, r CheckReport) (string, error) {
	l, ok := e.Registry.Snapshot().Get(r.Integration)
	if !ok {
		return "", fmt.Errorf("unknown integration %q", r.Integration)
	}
	m := l.Manifest
	name, rep, ok := m.reporter(r.Reporter)
	if !ok {
		return "", fmt.Errorf("integration %s has no reporter %q", r.Integration, r.Reporter)
	}
	state, ok := rep.States[r.State]
	if !ok {
		return "", fmt.Errorf("reporter %s.%s has no state %q", r.Integration, name, r.State)
	}
	action := rep.Create
	if rep.Update != "" && r.ID != "" {
		action = rep.Update
	}
	act := m.Actions[action]
	titleMax, summaryMax := DefaultTitleLimit, DefaultSummaryLimit
	if rep.Limits != nil {
		if rep.Limits.Title > 0 {
			titleMax = rep.Limits.Title
		}
		if rep.Limits.Summary > 0 {
			summaryMax = rep.Limits.Summary
		}
	}
	target := map[string]any{}
	for k := range rep.Target {
		target[k] = r.Target[k] // a field the workflow did not give is null
	}
	check := map[string]any{
		"name": r.Name, "state": state, "external_id": r.ExternalID, "target": target,
		"title": Cut(r.Title, titleMax), "summary": Cut(r.Summary, summaryMax),
		"step": orNil(r.Step), "details_url": orNil(r.DetailsURL), "id": orNil(r.ID),
	}
	env := expr.Env{"check": check}
	input := map[string]any{}
	for _, k := range sortedKeys(rep.Inputs) {
		if _, ok := act.Inputs[k]; !ok {
			continue // the other action's input
		}
		v, err := expr.EvalValue(rep.Inputs[k], env)
		if err != nil {
			return "", fmt.Errorf("reporter %s.%s input %s: %w", r.Integration, name, k, err)
		}
		input[k] = v
	}
	out, err := e.Execute(ctx, r.Integration+"."+action, input)
	if err != nil {
		if rep.Ignore != "" && ignored(rep.Ignore, err) {
			return r.ID, nil
		}
		return "", err
	}
	if id, ok := out["id"]; ok && id != nil {
		return expr.Stringify(id), nil
	}
	return r.ID, nil
}

// ignored evaluates a reporter's ignore condition over the action error.
func ignored(cond string, err error) bool {
	var ae *ActionError
	if !errors.As(err, &ae) {
		return false
	}
	c, perr := expr.ParseCondition(cond)
	if perr != nil {
		return false
	}
	ok, _ := c.EvalBool(expr.Env{"error": map[string]any{"status": float64(ae.Status), "message": ae.Msg}})
	return ok
}

// Cut shortens s to at most n characters, marking the cut with an
// ellipsis.
func Cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}
