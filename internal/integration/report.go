package integration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"icaro/internal/expr"
	"icaro/internal/secrets"
)

// CheckReport is one report of a commit check (ADR 0061): what the daemon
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
	ID string
	// MayExist says the check may be on the provider without its ID:
	// a create failed (and may have been kept), or a daemon that has
	// since stopped sent it. A reporter with find looks it up by
	// ExternalID before it creates it again.
	MayExist bool
	Target   map[string]any
	// Annotations are checked file annotations, sent only by a reporter
	// that takes them: the first batch with the report, the rest as
	// repeated updates.
	Annotations []map[string]any
}

// FindOutput is the output of a reporter's find action that lists the
// provider's checks.
const FindOutput = "checks"

// ReportResult is what a report left on the provider.
type ReportResult struct {
	// ID is the check's id on the provider, when its actions give one.
	ID string
	// URL is the check's page, from the reporter's link output.
	URL string
	// Warning says what was not sent, such as a failed annotations batch,
	// when the report itself was.
	Warning string
}

// PickReporter resolves the reporter a check uses: the named one, or the
// default, or its fallback when the reporter's create action has no
// configured credential. note says why the fallback was taken.
func (e *Executor) PickReporter(ctx context.Context, integ, name string) (picked, note string, err error) {
	l, ok := e.Registry.Snapshot().Get(integ)
	if !ok {
		return "", "", fmt.Errorf("unknown integration %q", integ)
	}
	m := l.Manifest
	name, rep, ok := m.reporter(name)
	if !ok {
		return "", "", fmt.Errorf("integration %s has no reporter", integ)
	}
	if rep.Fallback == "" {
		return name, "", nil
	}
	act := m.Actions[rep.Create]
	host := e.defaultHost(integ, m)
	for _, a := range act.Request.Auth {
		cred := ""
		switch m.Auth[a].Kind {
		case AuthNone:
			return name, "", nil
		case AuthGitHubApp:
			cred = integ + "." + CredAppID
		default:
			cred = integ + "." + m.Auth[a].Credential
		}
		ok, err := e.configured(ctx, cred, host)
		if errors.Is(err, secrets.ErrHostNotAllowed) {
			// Configured, but bound elsewhere: the report fails and says
			// so, rather than hiding the mistake behind the fallback.
			return name, "", nil
		}
		if err != nil {
			return "", "", err
		}
		if ok {
			return name, "", nil
		}
	}
	return rep.Fallback, fmt.Sprintf("reports through %s: %s needs %s, which is not configured", rep.Fallback, name, authNeeds(integ, m, act)), nil
}

// authNeeds names the credentials an action's auth list asks for.
func authNeeds(integ string, m *Manifest, act Action) string {
	var out []string
	for _, a := range act.Request.Auth {
		switch m.Auth[a].Kind {
		case AuthGitHubApp:
			out = append(out, "the GitHub App ("+integ+"."+CredAppID+" and "+integ+"."+CredAppPrivateKey+")")
		default:
			out = append(out, integ+"."+m.Auth[a].Credential)
		}
	}
	return strings.Join(out, " or ")
}

// defaultHost is the host an integration's actions go to by default:
// the configured base URL's, the manifest's default base URL's, or its
// first declared host.
func (e *Executor) defaultHost(integ string, m *Manifest) string {
	if e.Settings != nil {
		if u, err := url.Parse(e.Settings(integ).BaseURL); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	if f, ok := m.Config["base_url"]; ok {
		if u, err := url.Parse(f.Default); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	if len(m.Hosts) > 0 {
		return m.Hosts[0]
	}
	return ""
}

// Report sends one report through an integration's reporter: the create
// action the first time (or every time without update), update once the
// check has an id. Annotations beyond the first batch follow as updates.
func (e *Executor) Report(ctx context.Context, r CheckReport) (ReportResult, error) {
	l, ok := e.Registry.Snapshot().Get(r.Integration)
	if !ok {
		return ReportResult{}, fmt.Errorf("unknown integration %q", r.Integration)
	}
	m := l.Manifest
	name, rep, ok := m.reporter(r.Reporter)
	if !ok {
		return ReportResult{}, fmt.Errorf("integration %s has no reporter %q", r.Integration, r.Reporter)
	}
	state, ok := rep.States[r.State]
	if !ok {
		return ReportResult{}, fmt.Errorf("reporter %s.%s has no state %q", r.Integration, name, r.State)
	}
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
	var batches [][]map[string]any
	if a := rep.Annotations; a != nil {
		batches = Batches(r.Annotations, a.PerRequest, a.Max)
	}
	check := map[string]any{
		"name": r.Name, "state": state, "external_id": r.ExternalID, "target": target,
		"title": Cut(r.Title, titleMax), "summary": Cut(r.Summary, summaryMax),
		"step": orNil(r.Step), "details_url": orNil(r.DetailsURL), "id": orNil(r.ID), "annotations": nil,
	}
	res := ReportResult{ID: r.ID}
	if res.ID == "" && r.MayExist && rep.Find != "" && r.ExternalID != "" {
		out, err := e.reportOnce(ctx, r.Integration, name, rep, m.Actions[rep.Find], rep.Find, check)
		if err != nil {
			// Creating now could duplicate the check: try again later.
			return ReportResult{}, fmt.Errorf("find check %q: %w", r.Name, err)
		}
		if id := foundID(out[FindOutput], r.ExternalID); id != "" {
			res.ID = id
			check["id"] = id
		}
	}
	for i := 0; i == 0 || i < len(batches); i++ {
		if i < len(batches) {
			check["annotations"] = toAny(batches[i])
		}
		action := rep.Create
		if rep.Update != "" && res.ID != "" {
			action = rep.Update
		}
		out, err := e.reportOnce(ctx, r.Integration, name, rep, m.Actions[action], action, check)
		if err != nil {
			if i > 0 {
				res.Warning = fmt.Sprintf("annotations batch %d of %d: %s", i+1, len(batches), err)
				return res, nil
			}
			if rep.Ignore != "" && ignored(rep.Ignore, err) {
				return res, nil
			}
			return ReportResult{}, err
		}
		if id, ok := out["id"]; ok && id != nil {
			res.ID = expr.Stringify(id)
			check["id"] = res.ID
		}
		if u, _ := out[rep.Link].(string); rep.Link != "" && strings.HasPrefix(u, "https://") {
			res.URL = u
		}
		if rep.Update == "" {
			break // without update, only the first batch can be sent
		}
	}
	return res, nil
}

// foundID is the id of the check in a find action's list whose
// external_id is ext, "" when none is.
func foundID(list any, ext string) string {
	items, _ := list.([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m == nil || expr.Stringify(m["external_id"]) != ext {
			continue
		}
		if id := m["id"]; id != nil && expr.Stringify(id) != "" {
			return expr.Stringify(id)
		}
	}
	return ""
}

// reportOnce renders the reporter's inputs for one action and calls it.
func (e *Executor) reportOnce(ctx context.Context, integ, name string, rep Reporter, act Action, action string, check map[string]any) (map[string]any, error) {
	env := expr.Env{"check": check}
	input := map[string]any{}
	for _, k := range sortedKeys(rep.Inputs) {
		if _, ok := act.Inputs[k]; !ok {
			continue // the other action's input
		}
		v, err := expr.EvalValue(rep.Inputs[k], env)
		if err != nil {
			return nil, fmt.Errorf("reporter %s.%s input %s: %w", integ, name, k, err)
		}
		input[k] = v
	}
	return e.Execute(ctx, integ+"."+action, input)
}

// Batches splits annotations into batches of per, keeping at most max.
func Batches(list []map[string]any, per, max int) [][]map[string]any {
	if per <= 0 || len(list) == 0 {
		return nil
	}
	list = list[:min(len(list), max)]
	// The loop runs a count fixed up front, so no change to it can loop
	// for ever appending empty batches (mutation testing ran out of memory
	// on the earlier while-loop).
	n := (len(list) + per - 1) / per
	out := make([][]map[string]any, 0, n)
	for b := 0; b < n; b++ {
		lo := b * per
		out = append(out, list[lo:min(lo+per, len(list))])
	}
	return out
}

func toAny(list []map[string]any) []any {
	out := make([]any, len(list))
	for i, a := range list {
		out[i] = a
	}
	return out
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
