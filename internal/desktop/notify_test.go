package desktop

import (
	"fmt"
	"testing"
)

func TestWatcherRunFailures(t *testing.T) {
	var w Watcher
	old := State{Reachable: true, Failed: []Run{{ID: "old", Workflow: "w"}}}
	if n := w.Observe(old); len(n) != 0 {
		t.Fatalf("failures from before the app started are not news: %+v", n)
	}
	if n := w.Observe(old); len(n) != 0 {
		t.Fatal("no change, no notification")
	}
	s := State{Reachable: true, Failed: []Run{{ID: "r/1", Workflow: "deploy", Error: "exit 1"}, {ID: "r2", Workflow: "lint"}, {ID: "old", Workflow: "w"}}}
	n := w.Observe(s)
	if len(n) != 2 || n[0].Title != "Run failed: deploy" || n[0].Body != "exit 1" || n[0].Action != (Action{Kind: ActOpenUI, Arg: "runs/r%2F1"}) {
		t.Fatalf("%+v", n)
	}
	if n[1].Body != "Run r2" || n[0].ID == n[1].ID {
		t.Fatalf("%+v", n)
	}
	if n := w.Observe(s); len(n) != 0 {
		t.Fatal("each failure once")
	}
	// A partial poll moves nothing: an empty list there is not "no failures".
	if n := w.Observe(State{Reachable: true, Err: "injected"}); len(n) != 0 {
		t.Fatal(n)
	}
	if n := w.Observe(s); len(n) != 0 {
		t.Fatal("still seen after a partial poll")
	}

	var many []Run
	for i := range groupFailures + 1 {
		many = append(many, Run{ID: fmt.Sprint("m", i), Workflow: fmt.Sprint("w", i)})
	}
	n = w.Observe(State{Reachable: true, Failed: many})
	if len(n) != 1 || n[0].Title != "4 runs failed" || n[0].Body != "w0 and 3 more" || n[0].Action.Arg != "runs" {
		t.Fatalf("%+v", n)
	}
}

func TestWatcherDaemonReachability(t *testing.T) {
	w := Watcher{Misses: 2}
	w.Observe(State{Reachable: true})
	down := State{Err: "connection refused"}
	if n := w.Observe(down); len(n) != 0 {
		t.Fatal("one miss is not an outage")
	}
	n := w.Observe(down)
	if len(n) != 1 || n[0].Title != "Ícaro daemon is not reachable" || n[0].Body != "connection refused" || n[0].Action.Kind != ActStartDaemon {
		t.Fatalf("%+v", n)
	}
	if n := w.Observe(down); len(n) != 0 {
		t.Fatal("announced once")
	}
	n = w.Observe(State{Reachable: true})
	if len(n) != 1 || n[0].ID != "daemon-back" {
		t.Fatalf("%+v", n)
	}
	// A failure that happened while the daemon was down is news.
	n = w.Observe(State{Reachable: true, Failed: []Run{{ID: "x", Workflow: "w", Error: "the daemon stopped before the container started"}}})
	if len(n) != 1 || n[0].ID != "run-failed-x" {
		t.Fatalf("%+v", n)
	}

	var remote Watcher // Misses 0 counts as 1
	if n := remote.Observe(State{Remote: true}); len(n) != 1 || n[0].Action.Kind != ActNone {
		t.Fatalf("a TCP daemon cannot be started from the app: %+v", n)
	}
}

func TestWatcherBotFailures(t *testing.T) {
	var w Watcher
	old := State{Reachable: true, BotFailed: []BotDelivery{{ID: "old", Bot: "billing", Thread: "t0", Status: "failed"}}}
	if n := w.Observe(old); len(n) != 0 {
		t.Fatalf("failures from before the app started are not news: %+v", n)
	}
	s := State{Reachable: true, BotFailed: []BotDelivery{
		{ID: "d3", Bot: "billing", Thread: "t/1", Status: "interrupted", Text: "Why was it charged twice?", Error: "the daemon stopped"},
		{ID: "d2", Bot: "support", Thread: "t2", Status: "failed", Error: "docker is not reachable"},
		{ID: "d1", Bot: "support", Thread: "t2", Status: "failed", Text: "Triage ticket 77"},
		{ID: "old", Bot: "billing", Thread: "t0", Status: "failed"},
	}}
	n := w.Observe(s)
	if len(n) != 3 {
		t.Fatalf("%+v", n)
	}
	want := Notification{ID: "bot-failed-d3", Title: "Message to billing was interrupted", Body: "Why was it charged twice?: the daemon stopped",
		Action: Action{Kind: ActOpenUI, Arg: "bots/billing/t%2F1"}}
	if n[0] != want {
		t.Fatalf("%+v", n[0])
	}
	if n[1].Title != "Message to support failed" || n[1].Body != "docker is not reachable" || n[2].Body != "Triage ticket 77" {
		t.Fatalf("%+v", n[1:])
	}
	if n := w.Observe(s); len(n) != 0 {
		t.Fatal("each failure once")
	}

	// A bot listing that failed moves nothing, and holds back no run.
	partial := State{Reachable: true, BotErr: "injected", Failed: []Run{{ID: "r1", Workflow: "deploy"}}}
	if n := w.Observe(partial); len(n) != 1 || n[0].ID != "run-failed-r1" {
		t.Fatalf("%+v", n)
	}
	if n := w.Observe(s); len(n) != 0 {
		t.Fatal("still seen after a partial poll")
	}
	// Nor does a failed run listing hold back the bots.
	s.Err = "injected"
	s.BotFailed = append([]BotDelivery{{ID: "d4", Bot: "billing", Thread: "t1", Status: "failed", Text: "Again"}}, s.BotFailed...)
	if n := w.Observe(s); len(n) != 1 || n[0].ID != "bot-failed-d4" {
		t.Fatalf("%+v", n)
	}

	var many []BotDelivery
	for i := range groupFailures + 1 {
		many = append(many, BotDelivery{ID: fmt.Sprint("m", i), Bot: fmt.Sprint("b", i), Thread: "t"})
	}
	n = w.Observe(State{Reachable: true, BotFailed: many})
	if len(n) != 1 || n[0].Title != "4 messages to bots got no answer" || n[0].Body != "b0 and 3 more" || n[0].Action != (Action{Kind: ActOpenUI, Arg: "bots"}) {
		t.Fatalf("%+v", n)
	}
}

func TestWatcherHandoffs(t *testing.T) {
	var w Watcher
	// A bot already waiting when the app starts is news: it still waits.
	s := State{Reachable: true, Handoffs: []Handoff{
		{ID: "k1", Bot: "scout", Thread: "t/1", Message: "Solve the captcha\non the checkout page", Status: "requested"},
		{ID: "k2", Bot: "buyer", Thread: "t2", Status: "active"},
	}}
	n := w.Observe(s)
	want := Notification{ID: "bot-handoff-k1", Title: "scout needs a person in its browser", Body: "Solve the captcha on the checkout page",
		Action: Action{Kind: ActOpenUI, Arg: "bots/scout/t%2F1"}}
	if len(n) != 1 || n[0] != want {
		t.Fatalf("a request, not a lease a person holds: %+v", n)
	}
	if n := w.Observe(s); len(n) != 0 {
		t.Fatal("each request once")
	}
	// A request filed again after a lease ended without a decision is new.
	s.Handoffs = append(s.Handoffs, Handoff{ID: "k3", Bot: "scout", Thread: "t/1", Status: "requested"})
	n = w.Observe(s)
	if len(n) != 1 || n[0].ID != "bot-handoff-k3" || n[0].Body != "It waits for a person to take over its browser." {
		t.Fatalf("%+v", n)
	}
	// A failed listing moves nothing.
	if n := w.Observe(State{Reachable: true, HandoffErr: "injected"}); len(n) != 0 {
		t.Fatalf("%+v", n)
	}
	if n := w.Observe(s); len(n) != 0 {
		t.Fatalf("still seen after a failed listing: %+v", n)
	}
}
