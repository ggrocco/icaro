package desktop

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"icaro/internal/apiclient"
)

// Notification is a native notification the shell posts.
type Notification struct {
	// ID is stable per event, so the notification center replaces
	// rather than stacks repeats.
	ID     string
	Title  string
	Body   string
	Action Action // what clicking it does
}

// Watcher turns successive states into notifications: a run that failed
// since the last poll, a person's message to a bot that failed or was
// interrupted, a bot that asks a person to take over its browser, and the
// daemon becoming unreachable (and back).
type Watcher struct {
	// Misses is how many failed polls in a row make the daemon count as
	// unreachable; one slow answer is not an outage. Values below 1 mean 1.
	Misses int

	runs     diff
	bots     diff
	handoffs diff
	misses   int
	down     bool
	update   updateSeen
}

// updateSeen is the update state already told: the release offered, and
// after the first poll, the running version and the last rollback.
type updateSeen struct {
	baseline   bool
	offered    string
	current    string
	rolledBack time.Time
}

// diff finds the IDs of a newest-first list that are new since the last
// poll. The first poll is the baseline: what failed before the app
// started is history, not news. A list item that drops off never
// returns, so only the last poll's IDs are kept.
type diff struct {
	baseline bool
	seen     map[string]bool
}

// fresh returns the indexes of ids not seen in the last poll, and keeps
// ids for the next one.
func (d *diff) fresh(ids []string) []int {
	current := make(map[string]bool, len(ids))
	var out []int
	for i, id := range ids {
		current[id] = true
		if d.baseline && !d.seen[id] {
			out = append(out, i)
		}
	}
	d.baseline, d.seen = true, current
	return out
}

// More new failures than this in one poll become a single notification.
const groupFailures = 3

// Observe returns the notifications for a new state.
func (w *Watcher) Observe(s State) []Notification {
	if !s.Reachable {
		w.misses++
		if w.down || w.misses < max(w.Misses, 1) {
			return nil
		}
		w.down = true
		n := Notification{ID: "daemon-unreachable", Title: "Ícaro daemon is not reachable", Body: clip(s.Err, 200)}
		if !s.Remote {
			n.Action = Action{Kind: ActStartDaemon}
		}
		return []Notification{n}
	}
	w.misses = 0
	var out []Notification
	if w.down {
		w.down = false
		out = append(out, Notification{ID: "daemon-back", Title: "Ícaro daemon is reachable again", Action: Action{Kind: ActOpenUI}})
	}
	// A partial poll may have missed some failures; an empty list then
	// says nothing, so neither the baseline nor the diff moves.
	if s.Err == "" {
		out = append(out, w.runFailures(s.Failed)...)
	}
	if s.BotErr == "" {
		out = append(out, w.botFailures(s.BotFailed)...)
	}
	if s.HandoffErr == "" {
		out = append(out, w.handoffRequests(s.Handoffs)...)
	}
	if s.Update != nil {
		out = append(out, w.updates(*s.Update)...)
	}
	return out
}

// updates notifies once per release when a newer one is first offered,
// including one already offered when the app starts, and after the first
// poll, when the daemon comes back on another version or rolled an
// install back. Clicking one opens Settings.
func (w *Watcher) updates(u Update) []Notification {
	settings := Action{Kind: ActOpenUI, Arg: "settings"}
	seen := &w.update
	var out []Notification
	if seen.baseline && u.Current != seen.current && u.Current != "" {
		out = append(out, Notification{ID: "update-running-" + u.Current, Title: "Ícaro " + u.Current + " is running", Action: settings})
	}
	if seen.baseline && u.RolledBack != "" && !u.RolledBackAt.Equal(seen.rolledBack) {
		body := "It did not start; the previous version is back."
		if u.RollbackErr != "" {
			body += " " + u.RollbackErr
		}
		out = append(out, Notification{ID: "update-rolled-back-" + u.RolledBack, Title: "Ícaro " + u.RolledBack + " was rolled back", Body: clip(body, 200), Action: settings})
	}
	if u.Offered != "" && u.Offered != seen.offered {
		body := "Install it from the tray menu."
		switch {
		case !u.CanInstall && u.Command != "":
			body = "Update with: " + u.Command
		case !u.CanInstall && u.Reason != "":
			body = "Install it by hand: " + u.Reason
		}
		out = append(out, Notification{ID: "update-" + u.Offered, Title: "Ícaro " + u.Offered + " is available", Body: clip(body, 200), Action: settings})
		seen.offered = u.Offered
	}
	seen.baseline, seen.current, seen.rolledBack = true, u.Current, u.RolledBackAt
	return out
}

// handoffRequests notifies of bots that asked a person to take over their
// browser since the last poll; clicking one opens the bot's thread, where
// the request waits beside its screen. Unlike failures, a request already
// open when the app starts is news: the bot is still waiting.
func (w *Watcher) handoffRequests(hs []Handoff) []Notification {
	var waiting []Handoff
	var ids []string
	for _, h := range hs {
		if h.Status == apiclient.TakeoverRequested {
			waiting = append(waiting, h)
			ids = append(ids, h.ID)
		}
	}
	if !w.handoffs.baseline {
		w.handoffs.baseline = true // the first poll's requests are news too
	}
	var out []Notification
	for _, i := range w.handoffs.fresh(ids) {
		h := waiting[i]
		body := h.Message
		if body == "" {
			body = "It waits for a person to take over its browser."
		}
		out = append(out, Notification{ID: "bot-handoff-" + h.ID, Title: h.Bot + " needs a person in its browser", Body: clip(body, 200),
			Action: Action{Kind: ActOpenUI, Arg: "bots/" + url.PathEscape(h.Bot) + "/" + url.PathEscape(h.Thread)}})
	}
	return out
}

func (w *Watcher) runFailures(failed []Run) []Notification {
	ids := make([]string, len(failed))
	for i, r := range failed {
		ids[i] = r.ID
	}
	var fresh []Run
	for _, i := range w.runs.fresh(ids) {
		fresh = append(fresh, failed[i])
	}
	if len(fresh) > groupFailures {
		return []Notification{{ID: "runs-failed", Title: fmt.Sprintf("%d runs failed", len(fresh)),
			Body: fmt.Sprintf("%s and %d more", fresh[0].Workflow, len(fresh)-1), Action: Action{Kind: ActOpenUI, Arg: "runs"}}}
	}
	var out []Notification
	for _, r := range fresh {
		body := r.Error
		if body == "" {
			body = "Run " + r.ID
		}
		out = append(out, Notification{ID: "run-failed-" + r.ID, Title: "Run failed: " + r.Workflow, Body: clip(body, 200),
			Action: Action{Kind: ActOpenUI, Arg: "runs/" + url.PathEscape(r.ID)}})
	}
	return out
}

// botFailures notifies of people's messages to bots that got no answer;
// clicking one opens its thread.
func (w *Watcher) botFailures(failed []BotDelivery) []Notification {
	ids := make([]string, len(failed))
	for i, d := range failed {
		ids[i] = d.ID
	}
	var fresh []BotDelivery
	for _, i := range w.bots.fresh(ids) {
		fresh = append(fresh, failed[i])
	}
	if len(fresh) > groupFailures {
		return []Notification{{ID: "bots-failed", Title: fmt.Sprintf("%d messages to bots got no answer", len(fresh)),
			Body: fmt.Sprintf("%s and %d more", fresh[0].Bot, len(fresh)-1), Action: Action{Kind: ActOpenUI, Arg: "bots"}}}
	}
	var out []Notification
	for _, d := range fresh {
		title := "Message to " + d.Bot + " failed"
		if d.Status == apiclient.DeliveryInterrupted {
			title = "Message to " + d.Bot + " was interrupted"
		}
		body := d.Error
		if d.Text != "" {
			body = strings.TrimSuffix(clip(d.Text, 80)+": "+d.Error, ": ")
		}
		out = append(out, Notification{ID: "bot-failed-" + d.ID, Title: title, Body: clip(body, 200),
			Action: Action{Kind: ActOpenUI, Arg: "bots/" + url.PathEscape(d.Bot) + "/" + url.PathEscape(d.Thread)}})
	}
	return out
}
