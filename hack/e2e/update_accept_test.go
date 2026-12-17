//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/apiclient/rest"
	"icaro/internal/container"
	"icaro/internal/daemon"
	"icaro/internal/desktop"
	"icaro/internal/update"
)

// Phase 25's acceptance runs (ADR 0060): each starts a real daemon, this
// tree stamped as a release (installRelease), against a signed local
// release mirror. The daemon checks the mirror
// two minutes after it starts; the runs that need an answer sooner ask
// for a check, as Settings' "Check now" does. They run in parallel, each
// with its own state root.

// TestUpdateNotifyReachesEveryClient: with update.auto: notify, a new
// signed release reaches the web UI's event stream, the desktop tray and
// the CLI hint by the first automatic check. Nothing is downloaded or
// installed.
func TestUpdateNotifyReachesEveryClient(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	installed := installRelease(t, h, filepath.Join(h.home, "bin"))
	original, err := os.ReadFile(installed) //nolint:gosec // our copy
	if err != nil {
		t.Fatal(err)
	}
	const next = "v99.0.0"
	mirror := newReleaseMirror(t)
	mirror.publish(t, next, []byte("never downloaded"), flawNone)
	mirror.configure(t, h, "  auto: notify")
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	d := app(t, h)

	// The web UI's banner reads this stream.
	events := make(chan string, 16)
	sctx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go streamUpdates(sctx, d, events)

	// The first check runs two minutes after the daemon starts, well
	// inside one check interval (update.check_interval, at least 1h).
	st := waitUpdate(t, d, "the first check to find "+next, 3*time.Minute, func(s *apiclient.UpdateStatus) bool {
		return s.Available && s.Latest == next
	})
	if st.Policy.Auto != "notify" || st.Install.Mode != apiclient.UpdateModeSelf {
		t.Fatalf("policy and install mode: %+v %+v", st.Policy, st.Install)
	}
	gotEvent := false
	for deadline := time.After(30 * time.Second); !gotEvent; {
		select {
		case ev := <-events:
			gotEvent = strings.Contains(ev, `"latest":"`+next+`"`) && strings.Contains(ev, `"available":true`)
		case <-deadline:
			t.Fatal("the update event stream did not announce " + next)
		}
	}

	// The desktop app: a notification and the tray's install item.
	state := desktop.Fetch(ctx, d)
	var w desktop.Watcher
	notes := w.Observe(state)
	if !slices.ContainsFunc(notes, func(n desktop.Notification) bool { return n.Title == "Ícaro "+next+" is available" }) {
		t.Fatalf("desktop notifications: %+v", notes)
	}
	if !slices.ContainsFunc(desktop.Menu(state, desktop.Prefs{}), func(i desktop.Item) bool { return i.Label == "Install update "+next }) {
		t.Fatalf("tray menu: %+v", desktop.Menu(state, desktop.Prefs{}))
	}

	// The CLI hint: only on a terminal, so a script's output is not
	// touched.
	hint := "icaro " + next + " is available"
	if out := h.icaro(ctx, "session", "list"); strings.Contains(out, hint) {
		t.Fatalf("hint printed without a terminal:\n%s", out)
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("script"); err == nil {
			cmd := exec.CommandContext(ctx, "script", "-qec", h.bin+" session list", "/dev/null") //nolint:gosec // test binary
			cmd.Dir, cmd.Env = h.repo, h.env
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), hint) {
				t.Fatalf("CLI hint on a terminal: %v\n%s", err, out)
			}
		}
	}

	// Nothing was installed, or even downloaded.
	if st, err := updateStatus(d); err != nil || st.Pending != "" || st.LastInstall.Outcome != "" {
		t.Fatalf("state after notifying: %+v %v", st, err)
	}
	if mirror.downloaded() {
		t.Fatalf("notify downloaded the release: %v", mirror.requests())
	}
	sameFile(t, installed, original)
	notThere(t, update.StagedPath(installed), update.PrevPath(installed))
}

// streamUpdates sends each update event's data to out until ctx ends.
func streamUpdates(ctx context.Context, d *desktop.Daemon, out chan<- string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, daemon.SocketBaseURL+"/api/v1/update/events", nil)
	if err != nil {
		return
	}
	resp, err := daemon.HTTPClient(d.Layout, 0).Do(req)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			select {
			case out <- data:
			default:
			}
		}
	}
}

// TestUpdateInstallWaitsForQuietMoment: with update.auto: install, the
// daemon stages the release, waits while an assistant turn and an
// attached `icaro sh` are in flight, and installs once both end. The
// running session re-attaches to its container.
func TestUpdateInstallWaitsForQuietMoment(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	buildFakeAgent(t, h.bin)
	installed := installRelease(t, h, filepath.Join(h.home, "bin"))
	// The assistant's fake agent CLI, as in TestAssistant, which keeps
	// the default runtime under gVisor too.
	writeFile(t, filepath.Join(h.home, "config", "icaro.yaml"), `version: 1
sessions:
  default_profile: claude
profiles:
  claude:
    agent: claude
    image: `+FakeAgentImage+`
    egress: []
previews:
  enabled: false
assistant:
  idle_timeout: 5m
`)
	ns := container.Namespace(h.home)
	t.Cleanup(func() {
		if out, err := command("docker", "ps", "-aq", "--filter", "label="+container.LabelEgress+"="+ns+"/claude").Output(); err == nil {
			for _, id := range strings.Fields(string(out)) {
				_ = command("docker", "rm", "-f", id).Run()
			}
		}
		_ = command("docker", "network", "rm", "icaro-egress-"+ns+"-claude").Run()
	})
	const next = "v99.0.0"
	mirror := newReleaseMirror(t)
	mirror.publish(t, next, buildVersion(t, next), flawNone)
	mirror.configure(t, h, "  auto: install")
	initRepo(t, h)

	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	if out, err := h.icaroErr(ctx, "e2e\n", "login", "claude"); err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	h.icaro(ctx, "session", "create", "quiet")
	before := onlySession(t, h)
	h.icaro(ctx, "sh", before.ID, "--", "sh", "-c", "echo kept > /workspace/marker")
	chat := strings.TrimSpace(h.icaro(ctx, "assist", "new", "--title", "quiet"))
	d := app(t, h)
	pidBefore := daemonPID(t, h)

	// An assistant turn of about a minute, and a terminal for 30s.
	turn := make(chan string, 1)
	go func() {
		out, _ := h.icaroErr(ctx, "", "assist", "send", chat, "Count slowly")
		turn <- out
	}()
	waitFor(t, "the chat turn to run", func() bool {
		out, err := h.icaroErr(ctx, "", "assist", "show", chat, "--json")
		var c apiclient.ChatDetail
		if err != nil || json.Unmarshal([]byte(out), &c) != nil {
			return false
		}
		return slices.ContainsFunc(c.Messages, func(m apiclient.ChatMessage) bool { return m.Status == "running" })
	})
	terminal := make(chan string, 1)
	go func() {
		out, _ := h.icaroErr(ctx, "", "sh", before.ID, "--", "sleep", "30")
		terminal <- out
	}()

	checkNow(t, d)
	st := waitUpdate(t, d, "the release to be staged behind both", time.Minute, func(s *apiclient.UpdateStatus) bool {
		return s.Pending == next && strings.Contains(s.Waiting, "1 assistant turn") && strings.Contains(s.Waiting, "1 attached terminal")
	})
	if _, err := os.Stat(update.StagedPath(installed)); err != nil {
		t.Fatalf("nothing staged: %v (%+v)", err, st)
	}

	<-terminal
	waitUpdate(t, d, "the terminal to stop counting", 40*time.Second, func(s *apiclient.UpdateStatus) bool {
		return s.Pending == next && strings.Contains(s.Waiting, "1 assistant turn") && !strings.Contains(s.Waiting, "terminal")
	})
	if pid := daemonPID(t, h); pid != pidBefore {
		t.Fatalf("the daemon restarted during the assistant turn (pid %s, was %s)", pid, pidBefore)
	}

	if out := <-turn; !strings.Contains(out, "4") {
		t.Fatalf("the assistant turn was cut:\n%s", out)
	}
	st = waitUpdate(t, d, "the daemon to come back on "+next, 2*time.Minute, func(s *apiclient.UpdateStatus) bool {
		return s.Current == next
	})
	if st.LastInstall.Outcome != apiclient.UpdateInstalled || st.LastInstall.Version != next || st.Pending != "" {
		t.Fatalf("state after the install: %+v", st)
	}
	if pid := daemonPID(t, h); pid == pidBefore {
		t.Fatalf("daemon was not restarted (pid %s)", pid)
	}
	if _, err := os.Stat(update.PrevPath(installed)); err != nil {
		t.Fatalf("previous binary not kept: %v", err)
	}

	// The session re-attached to its container, as in Phase 8.
	var after sessionJSON
	waitFor(t, "the session to re-attach", func() bool {
		after = sessionByID(t, h, before.ID)
		return after.Status == "running"
	})
	if after.ContainerID != before.ContainerID {
		t.Fatalf("session after the update: %+v (before %+v)", after, before)
	}
	if got := h.icaro(ctx, "sh", after.ID, "--", "cat", "/workspace/marker"); !strings.Contains(got, "kept") {
		t.Fatalf("exec after the update: %s", got)
	}
}

// sessionByID returns one session of `icaro session list`.
func sessionByID(t *testing.T, h *harness, id string) sessionJSON {
	t.Helper()
	out, err := h.icaroErr(context.Background(), "", "session", "list", "--json")
	if err != nil {
		return sessionJSON{}
	}
	var list []sessionJSON
	_ = json.Unmarshal([]byte(out), &list)
	for _, s := range list {
		if s.ID == id {
			return s
		}
	}
	return sessionJSON{}
}

// TestUpdateRefusesBadReleases: a release whose signature or checksum is
// wrong is never staged, however the install is asked for (the install
// policy, Install now, icaro update --yes), and the error names the
// reason.
func TestUpdateRefusesBadReleases(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	installed := installRelease(t, h, filepath.Join(h.home, "bin"))
	original, err := os.ReadFile(installed) //nolint:gosec // our copy
	if err != nil {
		t.Fatal(err)
	}
	mirror := newReleaseMirror(t)
	mirror.configure(t, h, "  auto: install")
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	d := app(t, h)
	pidBefore := daemonPID(t, h)
	bin := buildVersion(t, "v99.0.0")

	for _, c := range []struct {
		version, flaw, reason string
	}{
		{"v98.0.0", flawSignature, update.ErrBadSignature.Error()},
		{"v99.0.0", flawChecksum, update.ErrChecksumMismatch.Error()},
	} {
		mirror.publish(t, c.version, bin, c.flaw)
		refused := func(how string, since time.Time) {
			t.Helper()
			st := waitUpdate(t, d, how+" to refuse "+c.version, time.Minute, func(s *apiclient.UpdateStatus) bool {
				return s.LastInstall.Version == c.version && s.LastInstall.At.After(since)
			})
			if st.LastInstall.Outcome != apiclient.UpdateFailed || !strings.Contains(st.LastInstall.Error, c.reason) || st.Pending != "" {
				t.Fatalf("%s, %s release: %+v", how, c.flaw, st.LastInstall)
			}
		}
		// The install policy stages what a check finds.
		since := time.Now()
		checkNow(t, d)
		refused("the install policy", since)
		// Install now, from the web UI or the tray.
		since = time.Now()
		if _, err := d.Client.InstallUpdate(ctx); err != nil {
			t.Fatalf("install now: %v", err)
		}
		refused("install now", since)
		// icaro update --yes.
		if out, err := h.icaroErr(ctx, "", "update", "--yes"); err == nil || !strings.Contains(out, c.reason) {
			t.Fatalf("icaro update --yes on a %s release: %v\n%s", c.flaw, err, out)
		}
		sameFile(t, installed, original)
		notThere(t, update.StagedPath(installed), update.PrevPath(installed))
	}
	if pid := daemonPID(t, h); pid != pidBefore {
		t.Fatalf("the daemon restarted (pid %s, was %s)", pid, pidBefore)
	}
}

// brokenRelease is an icaro that passes the smoke test (`version`
// answers) but whose daemon is broken: with onServe "fail" it breaks the
// database, as a bad migration would, and exits; with "old" it runs the
// previous binary, which answers with the wrong version.
func brokenRelease(version, onServe string) []byte {
	serve := `exec "$0.prev" "$@"`
	if onServe == "fail" {
		serve = `printf 'not a database' > "$ICARO_HOME/config/icaro.db"; echo "migration 99 failed" >&2; exit 1`
	}
	return []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    version) echo "icaro ` + version + `"; exit 0 ;;
    serve) ` + serve + ` ;;
  esac
done
exec "$0.prev" "$@"
`)
}

// rolledBack checks the state after the watcher rolled next back: the
// old daemon runs the old binary on its database, and next is not
// offered again.
func rolledBack(t *testing.T, h *harness, d *desktop.Daemon, installed string, original []byte, next, reason string, within time.Duration) {
	t.Helper()
	st := waitUpdate(t, d, "the old daemon to settle the rollback", within, func(s *apiclient.UpdateStatus) bool {
		return s.LastInstall.Outcome == apiclient.UpdateRolledBack && strings.Contains(s.LastInstall.Error, reason)
	})
	if st.LastInstall.Version != next || !strings.Contains(st.LastInstall.Error, reason) || st.Failed != next || st.Current == next {
		t.Fatalf("state after the rollback: %+v", st)
	}
	sameFile(t, installed, original)
	// The version is not offered again.
	if st := checkNow(t, d); st.Available || st.Latest != next {
		t.Fatalf("%s offered again: %+v", next, st)
	}
	if out := h.icaro(context.Background(), "update", "--check"); !strings.Contains(out, "is not offered") {
		t.Fatalf("icaro update --check after the rollback:\n%s", out)
	}
}

// TestUpdateRollsBackReleaseThatDoesNotStart: icaro update --yes hands
// off to a release whose daemon breaks the database and exits. The
// watcher rolls back at once: the previous binary and the database
// snapshot come back, and the old daemon runs on its data.
func TestUpdateRollsBackReleaseThatDoesNotStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	installed := installRelease(t, h, filepath.Join(h.home, "bin"))
	original, err := os.ReadFile(installed) //nolint:gosec // our copy
	if err != nil {
		t.Fatal(err)
	}
	const next = "v99.0.0"
	mirror := newReleaseMirror(t)
	mirror.publish(t, next, brokenRelease(next, "fail"), flawNone)
	mirror.configure(t, h)
	initRepo(t, h)
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	h.icaro(ctx, "session", "create", "keep")
	kept := onlySession(t, h)
	d := app(t, h)

	start := time.Now()
	out, err := h.icaroErr(ctx, "", "update", "--yes")
	if err == nil || !strings.Contains(out, "rolled back") || !strings.Contains(out, "did not start") {
		t.Fatalf("icaro update --yes to a broken release: %v\n%s", err, out)
	}
	if took := time.Since(start); took > update.HandoffTimeout {
		t.Fatalf("the rollback took %s", took)
	}
	rolledBack(t, h, d, installed, original, next, "did not start", time.Minute)
	// The snapshot replaced the broken database: the session is there.
	if got := onlySession(t, h); got.ID != kept.ID {
		t.Fatalf("session after the rollback: %+v (was %+v)", got, kept)
	}
}

// TestUpdateRollsBackReleaseWithWrongVersion: the install policy hands
// off to a release whose daemon answers with another version. The
// watcher waits its 60 seconds, then rolls back.
func TestUpdateRollsBackReleaseWithWrongVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	installed := installRelease(t, h, filepath.Join(h.home, "bin"))
	original, err := os.ReadFile(installed) //nolint:gosec // our copy
	if err != nil {
		t.Fatal(err)
	}
	const next = "v99.0.0"
	mirror := newReleaseMirror(t)
	mirror.publish(t, next, brokenRelease(next, "old"), flawNone)
	mirror.configure(t, h, "  auto: install")
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	d := app(t, h)
	pidBefore := daemonPID(t, h)

	st0 := checkNow(t, d)
	waitUpdate(t, d, "the handoff", time.Minute, func(s *apiclient.UpdateStatus) bool {
		return daemonPID(t, h) != pidBefore
	})
	// The old binary, run as the new one, answers at once and settles
	// the handoff as rolled back; the watcher gives it its 60 seconds,
	// then puts the old binary and the snapshot back.
	handedOff := time.Now()
	rolledBack(t, h, d, installed, original, next, "reports version "+st0.Current+", not "+next, update.HandoffTimeout+time.Minute)
	if took := time.Since(handedOff); took > update.HandoffTimeout+30*time.Second {
		t.Fatalf("the rollback took %s", took)
	}
	log, _ := os.ReadFile(filepath.Join(h.home, "logs", "update-watch.log"))
	if !strings.Contains(string(log), "rolling back the update") {
		t.Fatalf("watcher log:\n%s", log)
	}
}

// TestUpdateLeavesPackageManagerBinaries: a binary Homebrew installed is
// never replaced by the daemon, whatever the policy; every client is
// told the command to run instead.
func TestUpdateLeavesPackageManagerBinaries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	installed := installRelease(t, h, filepath.Join(h.home, "homebrew", "Cellar", "icaro", "1.0", "bin"))
	original, err := os.ReadFile(installed) //nolint:gosec // our copy
	if err != nil {
		t.Fatal(err)
	}
	const next, brew = "v99.0.0", "brew upgrade --cask icaro"
	mirror := newReleaseMirror(t)
	mirror.publish(t, next, buildVersion(t, next), flawNone)
	mirror.configure(t, h, "  auto: install")
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	d := app(t, h)

	st := checkNow(t, d)
	if !st.Available || st.Install.Mode != apiclient.UpdateModePackageManager || st.Install.Command != brew {
		t.Fatalf("state: %+v", st)
	}
	_, err = d.Client.InstallUpdate(ctx)
	var re *rest.Error
	if !errors.As(err, &re) || re.Status != http.StatusConflict || !strings.Contains(re.Msg, brew) {
		t.Fatalf("install now on a Homebrew binary: %v", err)
	}
	if out := h.icaro(ctx, "update", "--check"); !strings.Contains(out, "installed by a package manager: run "+brew) {
		t.Fatalf("icaro update --check:\n%s", out)
	}
	if n := (&desktop.Watcher{}).Observe(desktop.Fetch(ctx, d)); !slices.ContainsFunc(n, func(n desktop.Notification) bool {
		return strings.Contains(n.Body, brew)
	}) {
		t.Fatalf("desktop notifications: %+v", n)
	}
	// The install policy had a poll's time to act on it.
	time.Sleep(20 * time.Second)
	if mirror.downloaded() {
		t.Fatalf("the release was downloaded: %v", mirror.requests())
	}
	sameFile(t, installed, original)
	notThere(t, update.StagedPath(installed), update.PrevPath(installed))
}

// TestUpdateLeavesUnwritableBinaries: a binary in a directory the daemon
// cannot write is never replaced; the state says why.
func TestUpdateLeavesUnwritableBinaries(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes any directory")
	}
	h := newHarness(t)
	ctx := context.Background()
	dir := filepath.Join(h.home, "readonly")
	installed := installRelease(t, h, dir)
	original, err := os.ReadFile(installed) //nolint:gosec // our copy
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil { //nolint:gosec // a read-only directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) }) //nolint:gosec // so the state root can be removed
	const next = "v99.0.0"
	mirror := newReleaseMirror(t)
	mirror.publish(t, next, buildVersion(t, next), flawNone)
	mirror.configure(t, h, "  auto: install")
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	d := app(t, h)

	st := checkNow(t, d)
	if !st.Available || st.Install.Mode != apiclient.UpdateModeUnsupported || !strings.Contains(st.Install.Reason, "cannot write "+dir) {
		t.Fatalf("state: %+v", st)
	}
	_, err = d.Client.InstallUpdate(ctx)
	var re *rest.Error
	if !errors.As(err, &re) || re.Status != http.StatusConflict || !strings.Contains(re.Msg, "cannot write") {
		t.Fatalf("install now on an unwritable binary: %v", err)
	}
	time.Sleep(20 * time.Second)
	if mirror.downloaded() {
		t.Fatalf("the release was downloaded: %v", mirror.requests())
	}
	sameFile(t, installed, original)
}

// TestUpdateCheckOffMakesNoRequest: with update.check: false the daemon
// never asks the release source, past the time of its first check.
func TestUpdateCheckOffMakesNoRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	mirror := newReleaseMirror(t)
	mirror.publish(t, "v99.0.0", []byte("never downloaded"), flawNone)
	mirror.configure(t, h, "  check: false", "  auto: install")
	h.icaro(ctx, "init")
	h.icaro(ctx, "serve", "--background")
	d := app(t, h)

	st, err := updateStatus(d)
	if err != nil || st.Policy.Checks {
		t.Fatalf("state: %+v %v", st, err)
	}
	// Check now is refused, not sent.
	if _, err := d.Client.CheckUpdate(ctx); err == nil || !strings.Contains(err.Error(), "update.check") {
		t.Fatalf("check now with checks off: %v", err)
	}
	// The first automatic check would run two minutes after start.
	time.Sleep(2*time.Minute + 30*time.Second)
	if got := mirror.requests(); len(got) != 0 {
		t.Fatalf("the daemon asked the release source: %v", got)
	}
	if st, err := updateStatus(d); err != nil || !st.CheckedAt.IsZero() || st.Available {
		t.Fatalf("state after the wait: %+v %v", st, err)
	}
}
