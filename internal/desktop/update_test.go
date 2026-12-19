package desktop

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
)

func TestFetchUpdate(t *testing.T) {
	f, srv := newFakeAPI(t)
	if st := Fetch(context.Background(), remoteDaemon(srv)); st.Update != nil {
		t.Fatalf("a daemon without the update route has no update state: %+v", st.Update)
	}
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	f.set(func(f *fakeAPI) {
		f.update = &apiclient.UpdateStatus{Current: "v1.0.0", Latest: "v1.1.0", Available: true,
			Install:     apiclient.UpdateInstall{Mode: apiclient.UpdateModeSelf},
			LastInstall: apiclient.UpdateInstallRecord{Version: "v1.0.1", Outcome: apiclient.UpdateRolledBack, Error: "no health", At: at}}
	})
	st := Fetch(context.Background(), remoteDaemon(srv))
	want := Update{Current: "v1.0.0", Offered: "v1.1.0", CanInstall: true, RolledBack: "v1.0.1", RolledBackAt: at, RollbackErr: "no health"}
	if st.Update == nil || *st.Update != want {
		t.Fatalf("%+v", st.Update)
	}
}

func TestUpdateCondensed(t *testing.T) {
	base := apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true}
	cases := []struct {
		name string
		edit func(s *apiclient.UpdateStatus)
		want Update
	}{
		{"skipped", func(s *apiclient.UpdateStatus) { s.Skipped = "v2"; s.Install.Mode = apiclient.UpdateModeSelf },
			Update{Current: "v1", CanInstall: true}},
		{"package manager", func(s *apiclient.UpdateStatus) {
			s.Install = apiclient.UpdateInstall{Mode: apiclient.UpdateModePackageManager, Command: "brew upgrade icaro"}
		}, Update{Current: "v1", Offered: "v2", Command: "brew upgrade icaro"}},
		{"manual", func(s *apiclient.UpdateStatus) { s.Manual = true; s.Install.Mode = apiclient.UpdateModeSelf },
			Update{Current: "v1", Offered: "v2", Reason: "this release must be installed by hand; read its release notes"}},
		{"installed is not a rollback", func(s *apiclient.UpdateStatus) {
			s.Available = false
			s.LastInstall = apiclient.UpdateInstallRecord{Version: "v1", Outcome: apiclient.UpdateInstalled}
		}, Update{Current: "v1"}},
		{"staged", func(s *apiclient.UpdateStatus) {
			s.Pending = "v2"
			s.Install = apiclient.UpdateInstall{Mode: apiclient.UpdateModeUnsupported, Reason: "not writable"}
		}, Update{Current: "v1", Offered: "v2", Pending: "v2", Reason: "not writable"}},
	}
	for _, c := range cases {
		s := base
		c.edit(&s)
		if got := update(&s); *got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, *got, c.want)
		}
	}
}

func TestMenuUpdate(t *testing.T) {
	st := State{Reachable: true}
	menu := func(u Update) (string, []Item) {
		st.Update = &u
		items := Menu(st, Prefs{})
		return labels(items), items
	}
	if l, _ := menu(Update{Current: "v1"}); strings.Contains(l, "pdate") {
		t.Fatalf("nothing offered, nothing shown: %s", l)
	}
	l, items := menu(Update{Current: "v1", Offered: "v2", CanInstall: true})
	if it, ok := find(items, "Install update v2"); !ok || it.Action.Kind != ActInstall {
		t.Fatalf("%s", l)
	}
	if _, items = menu(Update{Current: "v1", Offered: "v2", Pending: "v2", CanInstall: true}); !hasAction(items, "Install update v2 now", ActInstall) {
		t.Fatal(labels(items))
	}
	if _, items = menu(Update{Current: "v1", Offered: "v2", Command: "brew upgrade icaro"}); !hasAction(items, "Update v2: brew upgrade icaro", ActOpenUI) {
		t.Fatal(labels(items))
	}
	if _, items = menu(Update{Current: "v1", Offered: "v2"}); !hasAction(items, "Update v2 available (install by hand)", ActOpenUI) {
		t.Fatal(labels(items))
	}
	st.Reachable = false
	if l, _ := menu(Update{Current: "v1", Offered: "v2", CanInstall: true}); strings.Contains(l, "Install update") {
		t.Fatalf("an unreachable daemon installs nothing: %s", l)
	}
}

func hasAction(items []Item, label string, kind ActionKind) bool {
	it, ok := find(items, label)
	return ok && it.Action.Kind == kind && (kind != ActOpenUI || it.Action.Arg == "settings")
}

func TestWatcherUpdates(t *testing.T) {
	w := Watcher{Misses: 5} // one missed poll is not an outage
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	observe := func(u *Update) []string {
		var out []string
		for _, n := range w.Observe(State{Reachable: true, Update: u}) {
			if n.Action != (Action{Kind: ActOpenUI, Arg: "settings"}) {
				t.Errorf("%s opens %+v", n.Title, n.Action)
			}
			out = append(out, n.Title+" | "+n.Body)
		}
		return out
	}
	check := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	// What is on offer when the app starts is told; an old rollback is not.
	check(observe(&Update{Current: "v1", Offered: "v2", CanInstall: true, RolledBack: "v1.5", RolledBackAt: at}),
		"Ícaro v2 is available | Install it from the tray menu.")
	check(observe(&Update{Current: "v1", Offered: "v2", CanInstall: true, RolledBack: "v1.5", RolledBackAt: at}))
	check(observe(nil))
	check(observe(&Update{Current: "v1", Offered: "v3", Command: "brew upgrade icaro"}), "Ícaro v3 is available | Update with: brew upgrade icaro")
	check(observe(&Update{Current: "v1", Offered: "v4", Reason: "not writable"}), "Ícaro v4 is available | Install it by hand: not writable")
	check(observe(&Update{Current: "v1", Offered: "v5"}), "Ícaro v5 is available | Install it from the tray menu.")
	// An install that came up, and one that was rolled back.
	w.Observe(State{Reachable: false})
	check(observe(&Update{Current: "v5"}), "Ícaro v5 is running | ")
	check(observe(&Update{Current: "v5", RolledBack: "v6", RolledBackAt: at.Add(time.Hour), RollbackErr: "health timed out"}),
		"Ícaro v6 was rolled back | It did not start; the previous version is back. health timed out")
	check(observe(&Update{Current: "v5", RolledBack: "v7", RolledBackAt: at.Add(2 * time.Hour)}),
		"Ícaro v7 was rolled back | It did not start; the previous version is back.")
}

func TestControllerInstallUpdate(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	r.ctrl.init()
	if err := r.ctrl.Do(ctx, Action{Kind: ActInstall}); err == nil {
		t.Fatal("a daemon without the update route cannot install")
	}
	r.api.set(func(f *fakeAPI) {
		f.update = &apiclient.UpdateStatus{Current: "v1", Latest: "v2", Available: true, Install: apiclient.UpdateInstall{Mode: apiclient.UpdateModeSelf}}
	})
	if err := r.ctrl.Do(ctx, Action{Kind: ActInstall}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.api.called(), "\n"), "POST /api/v1/update/install") {
		t.Fatal(r.api.called())
	}
	notes := r.ui.snapshot().notes
	if n := notes[len(notes)-1]; n.Title != "Installing Ícaro v2" {
		t.Fatalf("%+v", n)
	}
	r.api.set(func(f *fakeAPI) { f.update.Latest, f.update.Pending = "", "v3" })
	if err := r.ctrl.Do(ctx, Action{Kind: ActInstall}); err != nil {
		t.Fatal(err)
	}
	r.api.set(func(f *fakeAPI) { f.fail["POST /api/v1/update/install"] = http.StatusConflict })
	if err := r.ctrl.Do(ctx, Action{Kind: ActInstall}); err == nil {
		t.Fatal("a refused install is an error")
	}
	if failTitle(ActInstall) != "Could not install the update" {
		t.Fatal(failTitle(ActInstall))
	}
}
