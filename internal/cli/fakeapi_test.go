package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"icaro/internal/apiclient"
)

// fakeAPI serves canned responses, for client paths the real daemon only
// reaches with Docker (a running session, a run streaming logs).
func fakeAPI(t *testing.T, routes map[string]string) *apiclient.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		if strings.HasPrefix(body, "event:") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	daemonEnv(t)
	t.Setenv("ICARO_DAEMON__URL", srv.URL)
	t.Setenv("ICARO_DAEMON__TOKEN", "tok")
	return apiclient.New(srv.URL, "tok")
}

func TestFollowRunPrintsLogLines(t *testing.T) {
	c := fakeAPI(t, map[string]string{
		"GET /api/v1/runs/r1/events": "event: snapshot\ndata: {}\n\n" +
			"event: log\ndata: {\"step\":\"build\",\"line\":\"compiling\"}\n\n" +
			"event: log\ndata: {\"step\":\"test\",\"line\":\"ok\"}\n\n" +
			"event: end\ndata: {\"id\":\"r1\",\"status\":\"succeeded\"}\n\n",
		// A stream that asks for a resync falls back to polling the run.
		"GET /api/v1/runs/r2/events": "event: resync\ndata: {}\n\n",
		"GET /api/v1/runs/r2":        `{"id":"r2","status":"failed"}`,
	})
	var all strings.Builder
	run, err := followRun(context.Background(), c, "r1", "", &all)
	if err != nil || run.Status != "succeeded" || all.String() != "[build] compiling\n[test] ok\n" {
		t.Fatalf("all steps: %v %+v %q", err, run, all.String())
	}
	var one strings.Builder
	if _, err := followRun(context.Background(), c, "r1", "test", &one); err != nil || one.String() != "ok\n" {
		t.Fatalf("one step: %v %q", err, one.String())
	}
	run, err = followRun(context.Background(), c, "r2", "", &one)
	if err != nil || run.Status != "failed" {
		t.Fatalf("resync: %v %+v", err, run)
	}
	if _, err := followRun(context.Background(), c, "nope", "", &one); err == nil {
		t.Fatal("missing run streamed")
	}

	// The same stream through the CLI, which also checks the exit code.
	out, err := runCLI(t, "", "runs", "logs", "r1", "--follow")
	if err != nil || !strings.Contains(out, "[build] compiling") {
		t.Fatalf("runs logs --follow: %v\n%s", err, out)
	}
}

func TestUIReportsSocketHint(t *testing.T) {
	fakeAPI(t, map[string]string{})
	failCLI(t, "icaro ui talks to the local daemon socket", "ui", "--print")
}

func TestPrintIntegrationProblems(t *testing.T) {
	var b strings.Builder
	printIntegrationProblems(&b, &apiclient.IntegrationStatus{
		Warnings:       []string{"pack acme is behind"},
		Errors:         []apiclient.LoadError{{Pack: "local", File: "x.yaml", Error: "bad", ServingLastGood: true}, {Pack: "local", File: "y.yaml", Error: "worse"}},
		MissingSecrets: []string{"github.webhook_secret"},
	})
	for _, want := range []string{
		"warning: pack acme is behind",
		"error: local/x.yaml: bad (serving the last good version)",
		"error: local/y.yaml: worse\n",
		"missing webhook secret github.webhook_secret (icaro credential add github webhook_secret)",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("lacks %q:\n%s", want, b.String())
		}
	}
}

func TestReadInputArgFromStdin(t *testing.T) {
	restore := withStdio(t, "version: 1\n")
	b, err := readInputArg("-")
	restore()
	if err != nil || string(b) != "version: 1\n" {
		t.Fatalf("%v %q", err, b)
	}
}

func TestReadSecretWithoutTerminal(t *testing.T) {
	restore := withStdio(t, "s3cret\r\n")
	v, err := ReadSecret("ignored: ", &strings.Builder{})
	restore()
	if err != nil || v != "s3cret" {
		t.Fatalf("%v %q", err, v)
	}
}

// Stdin redirected from /dev/null (cron, CI, scripts) is a character
// device but not a terminal: ReadSecret reads it instead of running stty,
// and Confirm refuses without --yes.
func TestDevNullIsNotInteractive(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = devNull.Close() })
	if IsTerminal(devNull) {
		t.Fatalf("%s reported as a terminal", os.DevNull)
	}
	saved := os.Stdin
	os.Stdin = devNull
	v, err := ReadSecret("ignored: ", &strings.Builder{})
	os.Stdin = saved
	if err != nil || v != "" {
		t.Fatalf("ReadSecret from %s: %v %q", os.DevNull, err, v)
	}
	if ok, err := Confirm(devNull, io.Discard, "proceed?"); ok || err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("Confirm from %s: %v %v", os.DevNull, ok, err)
	}
}

func TestSessionPushCommand(t *testing.T) {
	fakeAPI(t, map[string]string{
		"POST /api/v1/sessions/s1/push": `{"session_id":"s1","remote":"origin","branch":"icaro/x","commit":"0123456789abcdef0123","forced":false}`,
		"POST /api/v1/sessions/s2/push": `{"session_id":"s2","remote":"up","branch":"icaro/y","commit":"abc","forced":true}`,
	})
	wantCLI(t, []string{"session", "push", "s1"}, "pushed icaro/x (0123456789ab) to origin")
	wantCLI(t, []string{"session", "push", "s1", "--json"}, `"branch": "icaro/x"`)
	// --force-with-lease asks first; "no" sends nothing.
	if out, err := runCLI(t, "n\n", "session", "push", "s2", "--remote", "up", "--force-with-lease"); err != nil || !strings.Contains(out, "Overwrite the remote branch of session s2 on up") {
		t.Fatalf("declined: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "y\n", "session", "push", "s2", "--remote", "", "--force-with-lease"); err != nil || !strings.Contains(out, "on origin") || !strings.Contains(out, "force-pushed (with lease) icaro/y (abc) to up") {
		t.Fatalf("confirmed: %v\n%s", err, out)
	}
	wantCLI(t, []string{"session", "push", "s2", "--force-with-lease", "--yes"}, "force-pushed")
	failCLI(t, "not found", "session", "push", "nope")
}

func TestSessionDesktopPrintsLink(t *testing.T) {
	fakeAPI(t, map[string]string{
		"GET /api/v1/sessions/s1": `{"id":"s1","status":"running"}`,
		"POST /api/v1/ui/link":    `{"url":"http://127.0.0.1:8787/ui/?token=abc","expires_in_seconds":60}`,
	})
	wantCLI(t, []string{"session", "desktop", "s1", "--print"}, "/ui/?token=abc#/sessions/s1/desktop\n", "single use")
	failCLI(t, "not found", "session", "desktop", "nope", "--print")
	fakeAPI(t, map[string]string{
		"GET /api/v1/sessions/s1": `{"id":"s1","status":"running"}`,
		"POST /api/v1/ui/link":    `{"url":"http://127.0.0.1:8787/ui/","trusted":true}`,
	})
	wantCLI(t, []string{"session", "desktop", "s1", "--print"}, "/ui/#/sessions/s1/desktop\n", "no sign-in needed")
}
