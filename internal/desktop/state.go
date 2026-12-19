package desktop

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"icaro/internal/apiclient"
)

// State is one poll of the daemon: everything the tray shows. It is built
// from the daemon's API alone, so after a restart (of the app or of the
// daemon) the next poll shows the same thing the web UI does.
type State struct {
	Reachable bool
	// Err is why the daemon is unreachable, or the first failed query of
	// a reachable one.
	Err string
	// Remote is a TCP daemon (daemon.url), which the app does not start.
	Remote    bool
	Running   []Run
	Waiting   []Run // parked on an approval, wait or await step
	Queued    []Run
	Failed    []Run // the most recent first
	Previews  []Preview
	Workflows []Workflow
	Usage     *Usage // nil until the first usage poll
	// BotFailed is people's messages to bots that failed or were
	// interrupted, the most recent first: a bot that needs a person (ADR
	// 0051). BotErr is why they could not be listed; it is kept apart from
	// Err so a bot problem never holds back the run notifications. A
	// daemon that runs no bots lists none, without an error.
	BotFailed []BotDelivery
	BotErr    string
	// Update is the daemon's update state (ADR 0060); nil when it could
	// not be read, e.g. from a daemon older than automatic updates.
	Update *Update
	// Handoffs is the bots that asked a person to take over their
	// computer's browser and still wait (ADR 0056), each request once.
	// HandoffErr is why they could not be listed, kept apart like BotErr.
	Handoffs   []Handoff
	HandoffErr string
}

// Update is what the tray shows of the daemon's update state.
type Update struct {
	Current string
	// Offered is the newer release the daemon offers: available and not
	// skipped. Empty when there is none.
	Offered string
	// Pending is a release staged and waiting for a quiet moment.
	Pending string
	// CanInstall is set when the daemon can install it itself; otherwise
	// Command is the package manager's, or Reason why it cannot.
	CanInstall bool
	Command    string
	Reason     string
	// RolledBack names the last automatic install that was rolled back,
	// with its time, so a new rollback is told apart from an old one.
	RolledBack   string
	RolledBackAt time.Time
	RollbackErr  string
}

// Handoff is a bot's open request for a person, or a person's lease that
// answers it.
type Handoff struct {
	ID      string // the takeover's
	Bot     string
	Thread  string
	Message string
	Status  string // requested or active
}

// Run is a run as the tray lists it.
type Run struct {
	ID       string
	Workflow string
	Status   string
	Error    string
}

// Preview is a preview as the tray lists it.
type Preview struct {
	ID     string
	Name   string // the worktree directory
	Status string
	URL    string
	Error  string
}

// Workflow is an active workflow the tray can start.
type Workflow struct {
	Name string
	// NeedsInput is set when a manual run must supply trigger fields;
	// the tray then opens the workflow in the UI instead of running it.
	NeedsInput bool
}

// BotDelivery is a person's message to a bot that got no answer.
type BotDelivery struct {
	ID     string
	Bot    string
	Thread string
	Status string // failed or interrupted
	Error  string
	Text   string // the message's first line
}

// Usage is today's usage in the report's time zone.
type Usage struct {
	Day      string
	Tokens   int64
	CostUSD  float64
	Unpriced bool // some usage had no price, so the cost is a floor
	LimitUSD float64
	Over     bool // a daily-limit alert fired for today
	Err      string
}

// Limits of what one poll fetches; the tray shows fewer.
const (
	listLimit   = 20
	failedLimit = 10
)

// Fetch polls the daemon. It never fails: an unreachable daemon is a
// State too.
func Fetch(ctx context.Context, d *Daemon) State {
	st := State{Remote: d.Remote}
	if err := d.Healthy(ctx); err != nil {
		st.Err = err.Error()
		return st
	}
	st.Reachable = true
	c := d.Client
	keep := func(err error) {
		if err != nil && st.Err == "" {
			st.Err = err.Error()
		}
	}
	var err error
	st.Running, err = runs(ctx, c, apiclient.RunRunning, listLimit)
	keep(err)
	st.Waiting, err = runs(ctx, c, apiclient.RunWaiting, listLimit)
	keep(err)
	st.Queued, err = runs(ctx, c, apiclient.RunQueued, listLimit)
	keep(err)
	st.Failed, err = runs(ctx, c, apiclient.RunFailed, failedLimit)
	keep(err)
	previews, err := c.ListPreviews(ctx)
	keep(err)
	for _, p := range previews {
		st.Previews = append(st.Previews, Preview{ID: p.ID, Name: filepath.Base(p.WorktreePath), Status: p.Status, URL: p.URL, Error: p.Error})
	}
	wfs, err := c.ListWorkflows(ctx)
	keep(err)
	for _, w := range wfs {
		if w.Status == apiclient.WorkflowActive {
			st.Workflows = append(st.Workflows, Workflow{Name: w.Name, NeedsInput: len(w.TriggerFields.Required) > 0})
		}
	}
	st.BotFailed, err = botFailures(ctx, c)
	if err != nil {
		st.BotErr = err.Error()
	}
	st.Handoffs, err = handoffs(ctx, c)
	if err != nil {
		st.HandoffErr = err.Error()
	}
	if us, err := c.UpdateStatus(ctx); err == nil {
		st.Update = update(us)
	}
	return st
}

// update condenses the daemon's update status. A release that must be
// installed by hand, or by the package manager, is still offered; the
// menu then says how instead of installing it.
func update(us *apiclient.UpdateStatus) *Update {
	u := &Update{Current: us.Current, Pending: us.Pending, Command: us.Install.Command, Reason: us.Install.Reason}
	if us.Available && us.Latest != "" && us.Latest != us.Skipped {
		u.Offered = us.Latest
	}
	u.CanInstall = us.Install.Mode == apiclient.UpdateModeSelf && !us.Manual
	if us.Manual {
		u.Reason = "this release must be installed by hand; read its release notes"
	}
	if li := us.LastInstall; li.Outcome == apiclient.UpdateRolledBack {
		u.RolledBack, u.RolledBackAt, u.RollbackErr = li.Version, li.At, li.Error
	}
	return u
}

// noBots reports an answer from a daemon that runs no bots: one without a
// session runtime answers 503, and one from before bots 404.
func noBots(err error) bool {
	var ae *apiclient.Error
	return errors.As(err, &ae) && (ae.Status == http.StatusServiceUnavailable || ae.Status == http.StatusNotFound)
}

// handoffs lists the bots waiting for a person to take over their
// browser: a handoff parks its deliveries as waiting, and the bot's
// computer holds the request. A bot's deliveries of one turn share one
// request, so each bot is asked once.
func handoffs(ctx context.Context, c *apiclient.Client) ([]Handoff, error) {
	ds, err := c.ListAllBotDeliveries(ctx, apiclient.BotDeliveryFilter{Statuses: []string{apiclient.DeliveryWaiting}, Limit: failedLimit})
	if noBots(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Handoff
	seen := map[string]bool{}
	for _, d := range ds {
		if seen[d.Bot] {
			continue
		}
		seen[d.Bot] = true
		t, err := c.GetBotTakeover(ctx, d.Bot)
		var ae *apiclient.Error
		if errors.As(err, &ae) && ae.Status < http.StatusInternalServerError {
			continue // the bot lost its computer, or is gone
		}
		if err != nil {
			return nil, err
		}
		if t == nil || t.ID == "" || t.Status == apiclient.TakeoverEnded {
			continue
		}
		thread := d.ThreadID
		for _, o := range ds {
			if o.Bot == d.Bot && o.ID == t.Delivery {
				thread = o.ThreadID
			}
		}
		out = append(out, Handoff{ID: t.ID, Bot: d.Bot, Thread: thread, Message: t.Message, Status: t.Status})
	}
	return out, nil
}

// botFailures lists people's messages to bots that failed or were
// interrupted. A daemon without a session runtime answers 503 and one
// from before bots 404: neither runs bots, so there are none.
func botFailures(ctx context.Context, c *apiclient.Client) ([]BotDelivery, error) {
	ds, err := c.ListAllBotDeliveries(ctx, apiclient.BotDeliveryFilter{
		Statuses: []string{apiclient.DeliveryFailed, apiclient.DeliveryInterrupted},
		Origins:  []string{apiclient.BotOriginPerson},
		Limit:    failedLimit,
	})
	if noBots(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]BotDelivery, 0, len(ds))
	for _, d := range ds {
		bd := BotDelivery{ID: d.ID, Bot: d.Bot, Thread: d.ThreadID, Status: d.Status, Error: d.Error}
		if d.Message != nil {
			bd.Text, _, _ = strings.Cut(strings.TrimSpace(d.Message.Body), "\n")
		}
		out = append(out, bd)
	}
	return out, nil
}

func runs(ctx context.Context, c *apiclient.Client, status string, limit int) ([]Run, error) {
	infos, err := c.ListRuns(ctx, "", status, limit)
	out := make([]Run, 0, len(infos))
	for _, r := range infos {
		out = append(out, Run{ID: r.ID, Workflow: r.Workflow, Status: r.Status, Error: r.Error})
	}
	return out, err
}

// FetchUsage summarizes today's usage. Parsing transcripts costs more
// than the other queries, so the controller polls it less often.
func FetchUsage(ctx context.Context, d *Daemon, now time.Time) *Usage {
	rep, err := d.Client.Usage(ctx, "0d")
	if err != nil {
		return &Usage{Err: err.Error()}
	}
	return summarize(rep, now)
}

func summarize(rep *apiclient.UsageReport, now time.Time) *Usage {
	loc := time.Local
	if rep.Timezone != "" && rep.Timezone != "Local" && rep.Timezone != "local" {
		if l, err := time.LoadLocation(rep.Timezone); err == nil {
			loc = l
		}
	}
	u := &Usage{Day: now.In(loc).Format(time.DateOnly), LimitUSD: rep.LimitUSD}
	var errs []error
	for _, r := range rep.Records {
		if r.Error != "" {
			errs = append(errs, errors.New(r.Error))
			continue
		}
		if r.Day != u.Day {
			continue
		}
		u.Tokens += r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
		if r.CostUSD != nil {
			u.CostUSD += *r.CostUSD
		} else {
			u.Unpriced = true
		}
	}
	for _, a := range rep.Alerts {
		if a.Day == u.Day {
			u.Over = true
		}
	}
	if u.Tokens == 0 && len(errs) > 0 {
		u.Err = errors.Join(errs...).Error()
	}
	return u
}
