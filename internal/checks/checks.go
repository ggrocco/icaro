// Package checks publishes workflow runs' status to the commits they are
// about (ADR 0061): GitHub and GitLab commit statuses, through the
// checks reporters of integration manifests.
//
// The reporter runs outside the step graph. It watches the event bus for
// run and step changes, reads the state from the store, and sends each
// check's latest state once. Reporting never blocks, fails or delays a
// run: a failed report is recorded on the check and retried with backoff.
//
// Ownership: one goroutine (Run) owns the set of runs due for a report
// and the spec cache; there are no mutexes.
package checks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"icaro/internal/integration"
	"icaro/internal/logs"
	"icaro/internal/store"
	"icaro/internal/workflow"
	"icaro/internal/workflow/events"
)

// Publisher sends one report through an integration's reporter; the
// integration action executor.
type Publisher interface {
	Report(ctx context.Context, r integration.CheckReport) (integration.ReportResult, error)
	// PickReporter resolves the reporter a new check uses: the named or
	// default one, or its fallback when its credentials are missing.
	PickReporter(ctx context.Context, integration, name string) (picked, note string, err error)
}

// Reporters resolves integrations' checks reporters; the workflow catalog.
type Reporters interface {
	Reporter(integration, name string) (workflow.ReporterInfo, bool)
}

// SecretValues lists the values to redact from what is sent.
type SecretValues interface {
	Values(ctx context.Context) ([]string, error)
}

// Options configure a Reporter. Store, Events, Publisher and Catalog are
// required.
type Options struct {
	Store     *store.Store
	Events    *events.Bus
	Publisher Publisher
	Catalog   Reporters
	// Secrets are redacted from titles and summaries; nil redacts only the
	// known token patterns.
	Secrets SecretValues
	// PublicURL is daemon.public_url: checks link to the run under it,
	// and to nothing without it.
	PublicURL string
	Log       *slog.Logger
	// Tick is how often due runs are reported (1s); Sweep how often every
	// active run and open check is looked at again (1m), which catches
	// what a dropped event missed.
	Tick  time.Duration
	Sweep time.Duration
	// RetryBase is the first retry delay, doubled per failed attempt up
	// to RetryMax (2s, 5m). A provider's Retry-After, when longer, wins.
	RetryBase time.Duration
	RetryMax  time.Duration
	Now       func() time.Time
}

// Reporter is the checks component.
type Reporter struct {
	o     Options
	log   *slog.Logger
	specs map[specKey]*workflow.Spec
	// started is when this reporter was built: a check recorded before
	// it was recorded by an earlier daemon, which may have sent it.
	started time.Time
}

type specKey struct {
	workflow string
	version  int
}

// New builds a reporter.
func New(o Options) *Reporter {
	if o.Tick <= 0 {
		o.Tick = time.Second
	}
	if o.Sweep <= 0 {
		o.Sweep = time.Minute
	}
	if o.RetryBase <= 0 {
		o.RetryBase = 2 * time.Second
	}
	if o.RetryMax <= 0 {
		o.RetryMax = 5 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Reporter{o: o, log: o.Log.With("component", "checks"), specs: map[specKey]*workflow.Spec{}, started: o.Now()}
}

// Name names the component.
func (r *Reporter) Name() string { return "checks" }

// Run reports until ctx ends.
func (r *Reporter) Run(ctx context.Context) error {
	sub := r.o.Events.SubscribeAll()
	defer func() { sub.Cancel() }()
	due := map[string]time.Time{}
	r.sweep(ctx, due)
	tick := time.NewTicker(r.o.Tick)
	defer tick.Stop()
	sweep := time.NewTicker(r.o.Sweep)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-sub.C:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				// Dropped for falling behind: resubscribe, then look at
				// everything, since events were lost.
				sub = r.o.Events.SubscribeAll()
				r.sweep(ctx, due)
				continue
			}
			if ev.Type != events.TypeRun && ev.Type != events.TypeStep {
				continue
			}
			if _, waiting := due[ev.RunID]; !waiting {
				due[ev.RunID] = r.o.Now()
			}
		case <-tick.C:
			r.flush(ctx, due)
		case <-sweep.C:
			r.sweep(ctx, due)
		}
	}
}

// sweep marks every active run and every run with an open check due.
func (r *Reporter) sweep(ctx context.Context, due map[string]time.Time) {
	var ids []string
	for _, status := range []string{store.RunQueued, store.RunRunning, store.RunWaiting} {
		runs, err := r.o.Store.ListRunsByStatus(ctx, status)
		if err != nil {
			r.log.Warn("list runs", "err", err)
			continue
		}
		for _, run := range runs {
			ids = append(ids, run.ID)
		}
	}
	open, err := r.o.Store.OpenCheckRuns(ctx)
	if err != nil {
		r.log.Warn("list open checks", "err", err)
	}
	now := r.o.Now()
	for _, id := range append(ids, open...) {
		if _, ok := due[id]; !ok {
			due[id] = now
		}
	}
}

// flush reports every run that is due.
func (r *Reporter) flush(ctx context.Context, due map[string]time.Time) {
	now := r.o.Now()
	for id, at := range due {
		if at.After(now) || ctx.Err() != nil {
			continue
		}
		delete(due, id)
		if retry := r.sync(ctx, id); retry > 0 {
			due[id] = r.o.Now().Add(retry)
		}
	}
}

// sync brings one run's checks up to date. It returns how long to wait
// before trying again, or 0 when nothing is left to retry.
func (r *Reporter) sync(ctx context.Context, runID string) time.Duration {
	run, err := r.o.Store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return 0
	}
	if err != nil {
		r.log.Warn("read run", "run", runID, "err", err)
		return r.o.RetryBase
	}
	spec, err := r.spec(ctx, run)
	if err != nil {
		r.log.Warn("read workflow version", "run", runID, "err", err)
		return 0
	}
	if len(spec.Checks) == 0 {
		return 0
	}
	rows, err := r.ensure(ctx, run, spec)
	if err != nil {
		r.log.Warn("record checks", "run", runID, "err", err)
		return r.o.RetryBase
	}
	steps, err := r.o.Store.GetStepRuns(ctx, runID)
	if err != nil {
		r.log.Warn("read steps", "run", runID, "err", err)
		return r.o.RetryBase
	}
	byID := map[string]*store.StepRun{}
	for _, st := range steps {
		byID[st.StepID] = st
	}
	var retry time.Duration
	for _, c := range rows {
		if c.OffReason != "" || store.CheckDone(c.State) {
			continue
		}
		want := stateOf(run, c, byID)
		if want == c.State {
			continue
		}
		if wait := r.send(ctx, run, spec, c, want, steps, byID); wait > 0 && (retry == 0 || wait < retry) {
			retry = wait
		}
	}
	return retry
}

// send reports one check's state and records the outcome.
func (r *Reporter) send(ctx context.Context, run *store.Run, spec *workflow.Spec, c *store.RunCheck, want string, steps []*store.StepRun, byID map[string]*store.StepRun) time.Duration {
	rep := integration.CheckReport{
		Integration: c.Integration, Reporter: c.Reporter, Name: c.Name, Step: c.StepID, State: want,
		ExternalID: c.ExternalID, ID: c.CheckID, Target: decodeTarget(c.TargetJSON),
		// Without an id, the check may still be on the provider: a create
		// failed after the provider kept it, or the daemon that sent it
		// stopped before recording the answer.
		MayExist: c.CheckID == "" && (c.Attempts > 0 || c.CreatedAt.Before(r.started)),
	}
	if r.o.PublicURL != "" {
		rep.DetailsURL = strings.TrimRight(r.o.PublicURL, "/") + "/#/runs/" + run.ID
	}
	var secrets []string
	if r.o.Secrets != nil {
		secrets, _ = r.o.Secrets.Values(ctx)
	}
	if c.StepID == "" {
		var dropped []string
		if store.CheckDone(want) {
			rep.Annotations, dropped = r.annotations(run, spec, c, steps)
		}
		rep.Title, rep.Summary = runText(run, spec, c, want, steps, secrets)
		if len(dropped) > 0 {
			rep.Summary += droppedNote(dropped)
		}
		rep.Summary = logs.RedactString(rep.Summary, secrets)
		redactAnnotations(rep.Annotations, secrets)
	} else {
		rep.Title, rep.Summary = stepText(byID[c.StepID], want, secrets)
	}
	res, err := r.o.Publisher.Report(ctx, rep)
	if err == nil {
		if res.Warning != "" {
			r.log.Info("check report incomplete", "run", run.ID, "check", c.Name, "warning", res.Warning)
		}
		if err := r.o.Store.CheckSent(ctx, run.ID, c.Idx, c.StepID, want, res.ID, res.URL); err != nil {
			r.log.Warn("record check", "run", run.ID, "check", c.Name, "err", err)
		}
		return 0
	}
	msg := err.Error()
	if err := r.o.Store.CheckFailed(ctx, run.ID, c.Idx, c.StepID, msg); err != nil {
		r.log.Warn("record check failure", "run", run.ID, "check", c.Name, "err", err)
	}
	r.log.Info("check report failed", "run", run.ID, "check", c.Name, "state", want, "err", msg)
	wait := backoff(r.o.RetryBase, r.o.RetryMax, c.Attempts+1)
	var ae *integration.ActionError
	if errors.As(err, &ae) && ae.RetryAfter > wait {
		wait = min(ae.RetryAfter, time.Hour)
	}
	return wait
}

// backoff is base doubled per attempt after the first, capped at max.
func backoff(base, max time.Duration, attempt int) time.Duration {
	d := base
	for i := 1; i < attempt && d < max; i++ {
		d *= 2
	}
	return min(d, max)
}

// spec returns the workflow version a run executes.
func (r *Reporter) spec(ctx context.Context, run *store.Run) (*workflow.Spec, error) {
	key := specKey{run.WorkflowID, run.WorkflowVersion}
	if s, ok := r.specs[key]; ok {
		return s, nil
	}
	v, err := r.o.Store.GetWorkflowVersion(ctx, run.WorkflowID, run.WorkflowVersion)
	if err != nil {
		return nil, err
	}
	s, _, err := workflow.Parse([]byte(v.SpecYAML), workflow.Options{})
	if err != nil {
		return nil, err
	}
	if s == nil {
		s = &workflow.Spec{}
	}
	r.specs[key] = s
	return s, nil
}
