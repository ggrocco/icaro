package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"icaro/internal/expr"
	"icaro/internal/integration"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

// Rerun events of the github integration (ADR 0061 §5).
const (
	eventCheckRunRerequested   = "check_run.rerequested"
	eventCheckSuiteRerequested = "check_suite.rerequested"
	externalPrefix             = "icaro:"
)

// AppID resolves the configured GitHub App's id; "" when there is none.
type AppID func(ctx context.Context) (string, error)

// Rerunner reruns a run when someone presses Re-run on a check it
// reported to GitHub. It sees every verified delivery's events, after
// the webhook pipeline checked the signature, and reruns only when:
//   - the event's app id is the configured GitHub App's;
//   - the check's external_id names a run of this daemon, whose recorded
//     target repository and SHA equal the event's;
//   - the run's reporter can be asked to rerun, and its workflow sets
//     rerun on that check.
//
// Every other delivery is recorded with the reason, and starts nothing.
// The rerun is the same workflow version and trigger payload, attributed
// to the GitHub user who asked, under the workflow's concurrency policy.
type Rerunner struct {
	Store   *store.Store
	Enqueue workflow.Enqueuer
	Catalog Reporters
	AppID   AppID
	Log     *slog.Logger
}

var _ integration.EventObserver = (*Rerunner)(nil)

// ObserveEvents handles the rerun events of a github delivery.
func (r *Rerunner) ObserveEvents(ctx context.Context, integ, deliveryID string, events []integration.EventResult) []integration.WorkflowResult {
	if integ != "github" {
		return nil
	}
	var out []integration.WorkflowResult
	for _, ev := range events {
		if ev.Error != "" || (ev.Event != eventCheckRunRerequested && ev.Event != eventCheckSuiteRerequested) {
			continue
		}
		res := r.handle(ctx, deliveryID, ev)
		for i := range res {
			res[i].Event = ev.Event
			if res[i].Workflow == "" {
				res[i].Workflow = "(rerun)"
			}
		}
		out = append(out, res...)
	}
	return out
}

// handle checks one rerun event and reruns what it names.
func (r *Rerunner) handle(ctx context.Context, deliveryID string, ev integration.EventResult) []integration.WorkflowResult {
	p := ev.Payload
	refuse := func(why string) []integration.WorkflowResult {
		if r.Log != nil {
			r.Log.Info("check rerun refused", "event", ev.Event, "delivery", deliveryID, "reason", why)
		}
		return []integration.WorkflowResult{{Skipped: "rerun refused: " + why}}
	}
	if r.Store == nil || r.Enqueue == nil || r.AppID == nil {
		return refuse("reruns are not available in this daemon")
	}
	app, err := r.AppID(ctx)
	if err != nil {
		return []integration.WorkflowResult{{Error: "rerun: " + err.Error()}}
	}
	if app == "" {
		return refuse("the GitHub App is not configured (github.app_id)")
	}
	if got := expr.Stringify(p["app_id"]); got != app {
		return refuse(fmt.Sprintf("the check belongs to GitHub App %s, not this daemon's", got))
	}
	repo, _ := p["repo"].(string)
	sha, _ := p["head_sha"].(string)
	sender, _ := p["sender"].(string)
	if ev.Event == eventCheckRunRerequested {
		ext, _ := p["external_id"].(string)
		return r.rerunCheck(ctx, deliveryID, ext, repo, sha, sender, refuse)
	}
	return r.rerunSuite(ctx, deliveryID, repo, sha, sender, refuse)
}

// rerunCheck reruns the run one check run names by its external_id.
func (r *Rerunner) rerunCheck(ctx context.Context, deliveryID, ext, repo, sha, sender string, refuse func(string) []integration.WorkflowResult) []integration.WorkflowResult {
	rest, ok := strings.CutPrefix(ext, externalPrefix)
	if !ok || rest == "" {
		return refuse("the check run's external_id does not name an icaro run")
	}
	runID, _, _ := strings.Cut(rest, ":")
	run, err := r.Store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(fmt.Sprintf("run %s is not a run of this daemon", runID))
	}
	if err != nil {
		return []integration.WorkflowResult{{Error: "rerun: " + err.Error()}}
	}
	checks, err := r.Store.ListRunChecks(ctx, run.ID)
	if err != nil {
		return []integration.WorkflowResult{{Workflow: run.WorkflowName, Error: "rerun: " + err.Error()}}
	}
	for _, c := range checks {
		if c.ExternalID != ext || c.Integration != "github" {
			continue
		}
		if why := r.eligible(ctx, run, c, repo, sha); why != "" {
			res := refuse(why)
			res[0].Workflow = run.WorkflowName
			return res
		}
		return []integration.WorkflowResult{r.rerun(ctx, deliveryID, run, sender)}
	}
	res := refuse(fmt.Sprintf("run %s reported no github check %s", run.ID, ext))
	res[0].Workflow = run.WorkflowName
	return res
}

// rerunSuite reruns, per workflow, the latest run that reported to the
// suite's commit with rerun set.
func (r *Rerunner) rerunSuite(ctx context.Context, deliveryID, repo, sha, sender string, refuse func(string) []integration.WorkflowResult) []integration.WorkflowResult {
	checks, err := r.Store.RunChecksForCommit(ctx, "github", sha)
	if err != nil {
		return refuse(err.Error())
	}
	latest := map[string]*store.Run{}
	var order []string
	for _, c := range checks {
		run, err := r.Store.GetRun(ctx, c.RunID)
		if err != nil || r.eligible(ctx, run, c, repo, sha) != "" {
			continue
		}
		key := run.WorkflowID
		prev, seen := latest[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || !run.CreatedAt.Before(prev.CreatedAt) {
			latest[key] = run
		}
	}
	if len(order) == 0 {
		return refuse(fmt.Sprintf("no run with rerun reported to %s at %s", repo, sha))
	}
	var out []integration.WorkflowResult
	for _, key := range order {
		out = append(out, r.rerun(ctx, deliveryID, latest[key], sender))
	}
	return out
}

// eligible says why a run's check may not be rerun from this event, or
// "" when it may.
func (r *Rerunner) eligible(ctx context.Context, run *store.Run, c *store.RunCheck, repo, sha string) string {
	target := decodeTarget(c.TargetJSON)
	if target["repo"] != repo || target["sha"] != sha {
		return fmt.Sprintf("run %s reported to %v at %v, not %s at %s", run.ID, target["repo"], target["sha"], repo, sha)
	}
	if r.Catalog != nil {
		if info, ok := r.Catalog.Reporter(c.Integration, c.Reporter); !ok || !info.Rerun {
			return fmt.Sprintf("run %s reported through %s, which cannot be asked to rerun", run.ID, c.Reporter)
		}
	}
	v, err := r.Store.GetWorkflowVersion(ctx, run.WorkflowID, run.WorkflowVersion)
	if err != nil {
		return fmt.Sprintf("run %s: workflow version %d: %s", run.ID, run.WorkflowVersion, err)
	}
	spec, _, err := workflow.Parse([]byte(v.SpecYAML), workflow.Options{})
	if err != nil || spec == nil || c.Idx >= len(spec.Checks) || !spec.Checks[c.Idx].Rerun {
		return fmt.Sprintf("workflow %s does not set rerun on this check", run.WorkflowName)
	}
	return ""
}

// rerun starts run again, as `icaro runs rerun` does.
func (r *Rerunner) rerun(ctx context.Context, deliveryID string, run *store.Run, sender string) integration.WorkflowResult {
	res := integration.WorkflowResult{Workflow: run.WorkflowName, RerunOf: run.ID}
	var trigger map[string]any
	if run.TriggerJSON != "" {
		if err := json.Unmarshal([]byte(run.TriggerJSON), &trigger); err != nil {
			res.Error = fmt.Sprintf("run %s trigger: %s", run.ID, err)
			return res
		}
	}
	actor := "github"
	if sender != "" {
		actor = "github:" + sender
	}
	got, err := r.Enqueue.EnqueueRun(ctx, workflow.EnqueueRequest{
		Workflow: run.WorkflowName, TriggerKind: run.TriggerKind, Trigger: trigger, Actor: actor,
		Version: run.WorkflowVersion, RerunOf: run.ID, DeliveryID: deliveryID,
		IdempotencyKey: "rerun:" + deliveryID + ":" + run.ID,
	})
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.RunID, res.Deduplicated, res.Skipped = got.RunID, got.Deduplicated, got.Skipped
	if r.Log != nil {
		r.Log.Info("check rerun", "run", run.ID, "new_run", got.RunID, "by", actor, "delivery", deliveryID)
	}
	return res
}
