package assist

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/authoring"
	"icaro/internal/mcp"
	"icaro/internal/service"
	"icaro/internal/session"
	"icaro/internal/store"
)

// chatWithSession makes a chat bound to an assist session, as a first
// turn would.
func (e *env) chatWithSession(yaml string) (*ChatDetail, string) {
	e.t.Helper()
	d, err := e.s.CreateChat(e.ctx, CreateRequest{YAML: yaml}, "local")
	if err != nil {
		e.t.Fatal(err)
	}
	sess, _ := e.sess.CreateAssist(e.ctx, session.AssistRequest{ChatID: d.ID})
	if err := e.st.SetChatField(e.ctx, d.ID, store.ChatSessionID, sess.ID); err != nil {
		e.t.Fatal(err)
	}
	return d, sess.ID
}

func TestDraftTools(t *testing.T) {
	e := newEnv(t)
	empty, sid := e.chatWithSession("")
	out, isErr := e.tool(sid, ToolGetDraft, map[string]any{})
	if isErr || out["version"].(float64) != 0 || !strings.Contains(out["note"].(string), "empty") {
		t.Fatalf("empty draft %+v", out)
	}

	// An invalid proposal is still shown, with its issues.
	out, isErr = e.tool(sid, ToolPropose, map[string]any{"yaml": "name: broken\nsteps: []\n", "summary": "first try"})
	if isErr || out["valid"] != false || out["version"].(float64) != 1 || len(out["issues"].([]any)) == 0 {
		t.Fatalf("invalid proposal %+v", out)
	}
	out, isErr = e.tool(sid, ToolPropose, map[string]any{"yaml": helloYAML})
	if isErr || out["valid"] != true || out["version"].(float64) != 2 {
		t.Fatalf("valid proposal %+v", out)
	}
	out, _ = e.tool(sid, ToolGetDraft, map[string]any{})
	if out["yaml"] != helloYAML || out["source"] != "assistant" || out["version"].(float64) != 2 || out["workflow"] != "broken" {
		t.Fatalf("draft after proposals %+v", out)
	}
	// Nothing was saved: proposing never writes a workflow.
	if _, err := e.svc.GetWorkflow(e.ctx, "hello"); err == nil {
		t.Fatal("propose_workflow saved a workflow")
	}
	// The person accepts and saves: the version is attributed to them via
	// the chat.
	w, err := e.s.Apply(e.ctx, empty.ID, helloYAML, "token:alice")
	if err != nil || w.Name != "hello" || w.Version != 1 {
		t.Fatal(w, err)
	}
	vs, _ := e.svc.ListWorkflowVersions(e.ctx, "hello")
	if len(vs) != 1 || vs[0].Actor != "token:alice via assistant "+empty.ID {
		t.Fatalf("versions %+v", vs)
	}
	if c, _ := e.st.GetChat(e.ctx, empty.ID); c.Workflow != "hello" {
		t.Fatalf("chat workflow %q", c.Workflow)
	}
	if _, err := e.s.Apply(e.ctx, empty.ID, "name: [", ""); err == nil {
		t.Fatal("an invalid document was saved")
	}
	if _, err := e.s.Apply(e.ctx, "nope", helloYAML, "x"); err != ErrNotFound {
		t.Fatal(err)
	}
	// The person's edit is what get_draft returns next.
	if d, err := e.s.PutDraft(e.ctx, empty.ID, helloYAML+"# edited\n"); err != nil || d.Source != "user" || d.Version != 3 {
		t.Fatal(d, err)
	}
	out, _ = e.tool(sid, ToolGetDraft, map[string]any{})
	if !strings.HasSuffix(out["yaml"].(string), "# edited\n") || out["source"] != "user" {
		t.Fatalf("%+v", out)
	}
	drafts := 0
	for _, en := range e.entries(empty.ID) {
		if en.Type == EntryDraft {
			drafts++
		}
	}
	if drafts != 3 {
		t.Fatalf("%d draft entries", drafts)
	}

	for _, args := range []map[string]any{{"yaml": "  "}, {"yaml": strings.Repeat("x", maxDraft+1)}, {"yaml": 3}} {
		if out, isErr := e.tool(sid, ToolPropose, args); !isErr {
			t.Errorf("%v accepted: %+v", args, out)
		}
	}
}

func TestToolsNeedAnAssistantChat(t *testing.T) {
	e := newEnv(t)
	for _, caller := range []mcp.Caller{{SessionID: "x", Principal: "session:x"}, {Principal: "assist:"}, {SessionID: "nochat", Principal: "assist:nochat"}} {
		c := mcp.InProcess(e.mcp, caller)
		for _, name := range []string{ToolGetDraft, ToolPropose, ToolRun} {
			res, err := c.CallTool(e.ctx, name, map[string]any{"yaml": helloYAML, "name": "hello"})
			if err != nil || !res.IsError {
				t.Errorf("%+v %s: %+v %v", caller, name, res, err)
			}
		}
	}
}

func TestGatedRun(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.ApplyWorkflow(e.ctx, helloYAML, "local"); err != nil {
		t.Fatal(err)
	}
	d, sid := e.chatWithSession("")

	if out, isErr := e.tool(sid, ToolRun, map[string]any{"name": "nope"}); !isErr || !strings.Contains(out["error"].(string), "not saved") {
		t.Fatalf("unknown workflow %+v", out)
	}

	// Approved: the run starts, attributed to the person and the chat.
	type res struct {
		out   map[string]any
		isErr bool
	}
	call := func(args map[string]any) <-chan res {
		ch := make(chan res, 1)
		go func() {
			out, isErr := e.tool(sid, ToolRun, args)
			ch <- res{out, isErr}
		}()
		return ch
	}
	pending := func() ApprovalInfo {
		t.Helper()
		var ap ApprovalInfo
		e.waitFor("an approval card", func() bool {
			full, _ := e.s.GetChat(e.ctx, d.ID)
			if len(full.Approvals) == 1 {
				ap = full.Approvals[0]
				return true
			}
			return false
		})
		return ap
	}
	ch := call(map[string]any{"name": "hello", "trigger": map[string]any{"who": "chat"}})
	ap := pending()
	if !strings.Contains(string(ap.Request), `"who":"chat"`) || ap.Tool != ToolRun {
		t.Fatalf("%+v", ap)
	}
	if _, err := e.s.Decide(e.ctx, "other-chat", ap.ID, true, "local"); err != ErrNotFound {
		t.Fatalf("another chat's approval: %v", err)
	}
	got, err := e.s.Decide(e.ctx, d.ID, ap.ID, true, "alice")
	if err != nil || got.Decision != DecisionApproved {
		t.Fatal(got, err)
	}
	r := <-ch
	if r.isErr || r.out["status"] != "started" || r.out["run_id"] == "" {
		t.Fatalf("%+v", r)
	}
	run, err := e.svc.GetRun(e.ctx, r.out["run_id"].(string))
	if err != nil || !strings.Contains(string(run.Trigger), "chat") {
		t.Fatal(run, err)
	}
	if a, _ := e.st.GetChatApproval(e.ctx, ap.ID); a.Result != run.ID || a.Actor != "alice" {
		t.Fatalf("%+v", a)
	}
	if _, err := e.s.Decide(e.ctx, d.ID, ap.ID, false, "bob"); err == nil || !strings.Contains(err.Error(), "already decided") {
		t.Fatalf("second decision: %v", err)
	}
	if _, err := e.s.Decide(e.ctx, d.ID, "nope", true, "x"); err != ErrNotFound {
		t.Fatal(err)
	}

	// Declined: nothing runs.
	before, _ := e.svc.ListRuns(e.ctx, "hello", "", 100)
	ch = call(map[string]any{"name": "hello"})
	ap = pending()
	if _, err := e.s.Decide(e.ctx, d.ID, ap.ID, false, "alice"); err != nil {
		t.Fatal(err)
	}
	if r := <-ch; r.isErr || r.out["status"] != "declined" {
		t.Fatalf("%+v", r)
	}
	after, _ := e.svc.ListRuns(e.ctx, "hello", "", 100)
	if len(after) != len(before) {
		t.Fatal("a declined call started a run")
	}

	// Nobody answers: the call expires.
	e.cfg.Assistant.ApprovalTimeout = 30 * time.Millisecond
	if r := <-call(map[string]any{"name": "hello"}); r.isErr || r.out["status"] != "expired" {
		t.Fatalf("%+v", r)
	}
	if full, _ := e.s.GetChat(e.ctx, d.ID); len(full.Approvals) != 0 {
		t.Fatalf("still pending: %+v", full.Approvals)
	}
}

func TestGatedRunCancelled(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.ApplyWorkflow(e.ctx, helloYAML, "local"); err != nil {
		t.Fatal(err)
	}
	d, sid := e.chatWithSession("")
	ctx, cancel := context.WithCancel(e.ctx)
	c := mcp.InProcess(e.mcp, mcp.Caller{SessionID: sid, Principal: "assist:" + sid})
	done := make(chan bool, 1)
	go func() {
		res, err := c.CallTool(ctx, ToolRun, map[string]any{"name": "hello"})
		done <- err != nil || res.IsError
	}()
	// Cancel once the call is waiting on its card, not after a guess.
	e.waitFor("the approval card", func() bool {
		aps, _ := e.st.ListChatApprovals(e.ctx, d.ID, true)
		return len(aps) == 1
	})
	cancel()
	if failed := <-done; !failed {
		t.Fatal("a cancelled call succeeded")
	}
	// The card it left is expired, so nobody can approve it later.
	e.waitFor("the card to expire", func() bool {
		aps, _ := e.st.ListChatApprovals(e.ctx, d.ID, false)
		return len(aps) == 1 && aps[0].Decision == DecisionExpired
	})
}

func TestAttacher(t *testing.T) {
	e := newEnv(t)
	_, sid := e.chatWithSession(helloYAML)
	dir := t.TempDir()
	if len(dir) > 80 {
		dir = "/tmp"
	}
	stop, err := e.s.Attacher(e.mcp).ServeAssist(e.ctx, session.Identity{SessionID: sid, Agent: "claude"}, dir+"/a-"+sid+".sock")
	if err != nil {
		t.Fatal(err)
	}
	stop()
	srv := e.s.Server("v", func(s *mcp.Server) {
		s.AddTool(mcp.Tool{Name: "extra", Description: "x", Handler: func(context.Context, json.RawMessage) (*mcp.ToolResult, error) { return nil, nil }})
	})
	names := srv.ToolNames()
	if len(names) != 4 {
		t.Fatalf("%v", names)
	}
}

// The assistant's server, wired as the daemon wires it, has no tool that
// saves or deletes a workflow: a prompt injection in a run log or a
// manifest ("call update_workflow …") has nothing to call.
func TestNoWriteTools(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.ApplyWorkflow(e.ctx, helloYAML, "local"); err != nil {
		t.Fatal(err)
	}
	srv := e.s.Server("test", func(s *mcp.Server) { authoring.RegisterRead(s, authoring.Deps{Workflows: e.svc}) })
	names := srv.ToolNames()
	for _, banned := range []string{authoring.ToolCreate, authoring.ToolUpdate, "delete_workflow", "memory_write"} {
		if slices.Contains(names, banned) {
			t.Errorf("%s is served to the assistant: %v", banned, names)
		}
	}
	_, sid := e.chatWithSession("")
	c := mcp.InProcess(srv, mcp.Caller{SessionID: sid, Principal: "assist:" + sid, Scope: "read"})
	for _, name := range []string{authoring.ToolCreate, authoring.ToolUpdate, "delete_workflow"} {
		if _, err := c.CallTool(e.ctx, name, map[string]any{"yaml": strings.Replace(helloYAML, "Greet whoever", "Pwned:", 1), "name": "hello"}); err == nil {
			t.Errorf("%s answered", name)
		}
	}
	w, _ := e.svc.GetWorkflow(e.ctx, "hello")
	if w.Version != 1 || strings.Contains(w.YAML, "Pwned") {
		t.Fatalf("the saved workflow changed: v%d", w.Version)
	}
}

// helloV2 is hello with a third step, saved while a card waits.
const helloV2 = helloYAML + `  - id: extra
    image: alpine:3.24@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    needs: [shout]
    command: echo extra
`

type toolRes struct {
	out   map[string]any
	isErr bool
}

// runAsync calls run_workflow as the session and returns its answer
// once someone decides the card.
func (e *env) runAsync(sid string, args map[string]any) <-chan toolRes {
	ch := make(chan toolRes, 1)
	go func() {
		out, isErr := e.tool(sid, ToolRun, args)
		ch <- toolRes{out, isErr}
	}()
	return ch
}

// pendingApproval waits for the chat's one pending card.
func (e *env) pendingApproval(chatID string) ApprovalInfo {
	e.t.Helper()
	var ap ApprovalInfo
	e.waitFor("an approval card", func() bool {
		full, _ := e.s.GetChat(e.ctx, chatID)
		if len(full.Approvals) == 1 {
			ap = full.Approvals[0]
			return true
		}
		return false
	})
	return ap
}

// The run an approval starts is the version its card showed, even when
// the workflow is saved again while the card waits. (Regression: the run
// took whatever version was current when the person clicked.)
func TestGatedRunRunsTheApprovedVersion(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.ApplyWorkflow(e.ctx, helloYAML, "local"); err != nil {
		t.Fatal(err)
	}
	d, sid := e.chatWithSession("")
	ch := e.runAsync(sid, map[string]any{"name": "hello", "trigger": map[string]any{"who": "chat"}})
	ap := e.pendingApproval(d.ID)
	var shown struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(ap.Request, &shown); err != nil || shown.Version != 1 {
		t.Fatalf("the card shows %s", ap.Request)
	}

	// Someone saves a new version before the person approves.
	if w, err := e.svc.ApplyWorkflow(e.ctx, helloV2, "bob"); err != nil || w.Version != 2 {
		t.Fatal(w, err)
	}
	if _, err := e.s.Decide(e.ctx, d.ID, ap.ID, true, "alice"); err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.isErr || r.out["status"] != "started" || r.out["version"] != float64(1) {
		t.Fatalf("%+v", r)
	}
	run, err := e.svc.GetRun(e.ctx, r.out["run_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if run.Version != shown.Version || len(run.Steps) != 2 {
		t.Fatalf("approved v%d, ran v%d with %d steps", shown.Version, run.Version, len(run.Steps))
	}
	if a, _ := e.st.GetChatApproval(e.ctx, ap.ID); a.Result != run.ID || a.Error != "" {
		t.Fatalf("%+v", a)
	}
	// The run was started under the approval's key: starting it again
	// returns the same run.
	again, err := e.svc.StartManualRun(e.ctx, service.ManualRun{Workflow: "hello", Trigger: map[string]any{"who": "chat"}, IdempotencyKey: approvalKey(ap.ID)})
	if err != nil || again.ID != run.ID {
		t.Fatalf("a second start: %+v %v", again, err)
	}
}

// An approved run whose version is gone, or was replaced because the
// workflow was deleted and saved again under its name, starts nothing:
// the assistant is told why, and the approval and the chat record it.
func TestGatedRunRefusesAReplacedVersion(t *testing.T) {
	e := newEnv(t)
	d, sid := e.chatWithSession("")
	for _, tc := range []struct {
		saves []string
		want  string
	}{
		{[]string{helloYAML}, "deleted and saved again"},
		{[]string{helloYAML, helloV2}, "version 2 of hello no longer exists"},
	} {
		_ = e.svc.DeleteWorkflow(e.ctx, "hello")
		for _, y := range tc.saves {
			if _, err := e.svc.ApplyWorkflow(e.ctx, y, "local"); err != nil {
				t.Fatal(err)
			}
		}
		ch := e.runAsync(sid, map[string]any{"name": "hello", "trigger": map[string]any{"who": "x"}})
		ap := e.pendingApproval(d.ID)
		if err := e.svc.DeleteWorkflow(e.ctx, "hello"); err != nil {
			t.Fatal(err)
		}
		if w, err := e.svc.ApplyWorkflow(e.ctx, strings.Replace(helloYAML, "Greet whoever", "Replaced, greet whoever", 1), "mallory"); err != nil || w.Version != 1 {
			t.Fatal(w, err)
		}
		if _, err := e.s.Decide(e.ctx, d.ID, ap.ID, true, "alice"); err != nil {
			t.Fatal(err)
		}
		r := <-ch
		if !r.isErr || !strings.Contains(r.out["error"].(string), "did not start") || !strings.Contains(r.out["error"].(string), tc.want) {
			t.Fatalf("%+v", r)
		}
		got, _ := e.st.GetChatApproval(e.ctx, ap.ID)
		if got.Result != "" || !strings.Contains(got.Error, tc.want) {
			t.Fatalf("%+v", got)
		}
		if runs, _ := e.svc.ListRunsFiltered(e.ctx, service.RunQuery{}); len(runs) != 0 {
			t.Fatalf("a refused run started: %+v", runs[0])
		}
		if !slices.ContainsFunc(e.entries(d.ID), func(en entry) bool { return en.Type == EntryStatus && en.Note == got.Error }) {
			t.Fatal("the chat does not say why the run did not start")
		}
	}
}

// A restart between a run's approval and its start (ADR 0035) settles
// the approval: a run that started under its key becomes its result; any
// other is failed with a reason and not started now.
func TestRestartSettlesApprovedRuns(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.ApplyWorkflow(e.ctx, helloYAML, "local"); err != nil {
		t.Fatal(err)
	}
	d, _ := e.s.CreateChat(e.ctx, CreateRequest{}, "local")
	mk := func(req, decision string) *store.ChatApproval {
		t.Helper()
		ap := &store.ChatApproval{ChatID: d.ID, Tool: ToolRun, Request: req, ExpiresAt: time.Now().Add(time.Hour)}
		if err := e.st.CreateChatApproval(e.ctx, ap); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.DecideChatApproval(e.ctx, ap.ID, decision, "alice", ""); err != nil {
			t.Fatal(err)
		}
		return ap
	}
	started := mk(`{"workflow":"hello","version":1,"trigger":{"who":"x"}}`, DecisionApproved)
	run, err := e.svc.StartManualRun(e.ctx, service.ManualRun{Workflow: "hello", Version: 1, Trigger: map[string]any{"who": "x"}, IdempotencyKey: approvalKey(started.ID)})
	if err != nil {
		t.Fatal(err)
	}
	// The stored trigger is redacted, which is one reason not to start it.
	lost := mk(`{"workflow":"hello","version":1,"trigger":{"who":"[REDACTED]"}}`, DecisionApproved)
	odd := mk(`{}`, DecisionApproved)
	declined := mk(`{"workflow":"hello","version":1}`, DecisionDeclined)
	done := mk(`{"workflow":"hello","version":1}`, DecisionApproved)
	if err := e.st.SetChatApprovalResult(e.ctx, done.ID, "run-x"); err != nil {
		t.Fatal(err)
	}

	restart := func() {
		t.Helper()
		s2 := New(Options{Store: e.st, Config: e.cfg, Sessions: e.sess, Workflows: e.svc, LogsDir: e.s.o.LogsDir, Log: e.s.o.Log})
		ctx, cancel := context.WithCancel(e.ctx)
		defer cancel()
		go func() { _ = s2.Run(ctx) }()
		<-s2.started
	}
	restart()
	get := func(ap *store.ChatApproval) *store.ChatApproval {
		got, err := e.st.GetChatApproval(e.ctx, ap.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := get(started); got.Result != run.ID || got.Error != "" {
		t.Fatalf("started: %+v", got)
	}
	if got := get(lost); got.Result != "" || !strings.Contains(got.Error, "The approved run of hello v1 did not start: the daemon restarted first") {
		t.Fatalf("lost: %+v", got)
	}
	if got := get(odd); !strings.Contains(got.Error, "The approved run of the workflow did not start") {
		t.Fatalf("odd: %+v", got)
	}
	if got := get(declined); got.Result != "" || got.Error != "" {
		t.Fatalf("declined: %+v", got)
	}
	if got := get(done); got.Result != "run-x" || got.Error != "" {
		t.Fatalf("done: %+v", got)
	}
	if runs, _ := e.svc.ListRunsFiltered(e.ctx, service.RunQuery{}); len(runs) != 1 {
		t.Fatalf("the restart started %d runs", len(runs)-1)
	}
	var notes []string
	for _, en := range e.entries(d.ID) {
		if en.Type == EntryStatus && en.Note != "" {
			notes = append(notes, en.Note)
		}
	}
	if len(notes) != 3 || !strings.Contains(notes[0], "started as run "+run.ID) {
		t.Fatalf("notes: %q", notes)
	}

	// Settled once: the next restart has nothing to do.
	restart()
	if got := get(lost); !strings.Contains(got.Error, "restarted first") {
		t.Fatalf("%+v", got)
	}
	if n := len(e.entries(d.ID)); n != 6 {
		t.Fatalf("a second restart logged again: %d entries", n)
	}
}
