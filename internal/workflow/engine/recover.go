package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"icaro/internal/expr"
	"icaro/internal/origin"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

// Recovery and untrusted input (ADR 0062).

const (
	// maxUntrusted caps each untrusted text an agent is given.
	maxUntrusted = 64 << 10
	// maxRecoveryNote caps the note a recovery leaves for the retry.
	maxRecoveryNote = 4 << 10
	// recoveryAttemptBase numbers a recovery's container and log apart
	// from the step's attempts: recovery n runs as attempt base+n.
	recoveryAttemptBase = 1000
	// untrustedHeading opens the untrusted texts after an agent's prompt.
	untrustedHeading = "\n\n## Untrusted input\n\n"
)

// recoveryInstructions are the built-in instructions of every recovery.
const recoveryInstructions = `A step of a workflow run failed. You decide whether retrying it can succeed.

You work in the step's workspace, the current directory. You may change files there to fix what made the step fail: the retried attempt sees your changes. Do not push, and change nothing outside the workspace.

When you are done, write your decision to /icaro/output.json as a JSON object:

    {"decision": "retry", "note": "what you found and what you changed"}

The decision is "retry" or "fail". Choose "retry" only when you changed something that should make the step pass, or the failure looks transient. Keep the note to a few sentences: the retried attempt and the people reading the run see it. Anything else, or no decision, fails the step.`

// cut cuts s to at most n bytes, on a character boundary, saying so.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n] + "\n(cut)"
}

// untrustedInput renders an agent step's untrusted texts, and a recovery's
// note when the attempt follows one, as envelopes after the prompt. The
// notes name each text and its size for the log, never the text.
func (rx *runExec) untrustedInput(st *workflow.StepSpec, env expr.Env) (string, []string, error) {
	keys := make([]string, 0, len(st.Agent.Untrusted))
	for k := range st.Agent.Untrusted {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts, notes []string
	source := rx.run.WorkflowName + "/" + st.ID + "/"
	for _, k := range keys {
		v, err := expr.RenderString(st.Agent.Untrusted[k], env)
		if err != nil {
			return "", nil, fmt.Errorf("untrusted.%s: %w", k, err)
		}
		note := fmt.Sprintf("untrusted input %s: %d bytes", k, len(v))
		if len(v) > maxUntrusted {
			note += fmt.Sprintf(", cut to %d", maxUntrusted)
		}
		notes = append(notes, note)
		parts = append(parts, origin.Wrap(source+k, cut(v, maxUntrusted)))
	}
	if run, ok := env["run"].(map[string]any); ok {
		if note, _ := run["recovery_note"].(string); note != "" {
			notes = append(notes, fmt.Sprintf("untrusted input recovery: %d bytes (the note of the last recovery)", len(note)))
			parts = append(parts, origin.Wrap(source+"recovery", note))
		}
	}
	if len(parts) == 0 {
		return "", nil, nil
	}
	return untrustedHeading + strings.Join(parts, "\n\n"), notes, nil
}

// recoveryStep is the agent step a recovery of st runs as: its profile,
// no memory, the step's repository (so it works in the same worktree) and
// timeout, and the decision read from /icaro/output.json.
func recoveryStep(st *workflow.StepSpec) *workflow.StepSpec {
	off := false
	return &workflow.StepSpec{
		ID: st.ID, Repository: st.Repository, Timeout: st.Timeout,
		Agent:   &workflow.AgentSpec{Profile: st.Recover.Profile, Memory: &off},
		Outputs: map[string]string{"out": "json:$"},
	}
}

// isRecovery reports whether attempt numbers a recovery's container.
func isRecovery(attempt int) bool { return attempt > recoveryAttemptBase }

// withoutWorkflowEnv drops the workflow env, which may carry secrets, from
// a recovery's environment: it gets no secrets (ADR 0062).
func (rx *runExec) withoutWorkflowEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := rx.env[k]; ok {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// recoveries are the step's recoveries so far.
func recoveries(row *store.StepRun) []workflow.Recovery {
	var out []workflow.Recovery
	_ = json.Unmarshal([]byte(row.RecoveriesJSON), &out)
	return out
}

// retriesGranted is how many attempts the step's recoveries added.
func retriesGranted(row *store.StepRun) int {
	n := 0
	for _, r := range recoveries(row) {
		if r.Decision == workflow.RecoverRetry {
			n++
		}
	}
	return n
}

// recoveryVars are what run.recoveries and run.recovery_note read.
func recoveryVars(row *store.StepRun) (count int, note string) {
	recs := recoveries(row)
	if len(recs) > 0 && recs[len(recs)-1].Decision == workflow.RecoverRetry {
		note = recs[len(recs)-1].Note
	}
	return len(recs), note
}

// recover asks the step's recovery agent whether the failed attempt is
// retried, records its answer on the step, and reports whether it said
// retry. It runs only on a step with recoveries left; the row keeps its
// own attempt (the recovery's container and log go under attempt
// recoveryAttemptBase+n).
func (rx *runExec) recover(ctx context.Context, st *workflow.StepSpec, row *store.StepRun, env expr.Env, attempt int, failure error) bool {
	recs := recoveries(row)
	if st.Recover == nil || len(recs) >= st.Recover.Recoveries() {
		return false
	}
	n := len(recs) + 1
	rec := workflow.Recovery{Attempt: attempt, Decision: workflow.RecoverFail, LogAttempt: recoveryAttemptBase + n}
	saved := *row
	row.Error = fmt.Sprintf("attempt %d failed: %v; an agent is looking at it", attempt, failure)
	rx.persist(context.WithoutCancel(ctx), row)
	rx.e.log.Info("step failed, recovering", "run", rx.run.ID, "step", st.ID, "attempt", attempt, "recovery", n)

	outputs, err := rx.runRecovery(ctx, st, row, env, attempt, n, failure, recs)
	usage := row.Usage
	*row = saved
	row.Usage = usage
	if ctx.Err() != nil {
		return false // cancel or shutdown: nothing decided
	}
	switch {
	case err != nil:
		rec.Error = rx.redact.RedactString(err.Error())
	default:
		doc, _ := outputs["out"].(map[string]any)
		d, _ := doc["decision"].(string)
		note, _ := doc["note"].(string)
		rec.Note = cut(strings.TrimSpace(note), maxRecoveryNote)
		switch strings.ToLower(strings.TrimSpace(d)) {
		case workflow.RecoverRetry:
			rec.Decision = workflow.RecoverRetry
		case workflow.RecoverFail:
		default:
			rec.Error = fmt.Sprintf("the agent wrote no decision (got %q)", cut(d, 64))
		}
	}
	rec.At = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(append(recs, rec))
	row.RecoveriesJSON = string(b)
	if rec.Decision == workflow.RecoverRetry {
		row.Error = fmt.Sprintf("attempt %d failed: %v; recovery %d says retry", attempt, failure, n)
	}
	// Recorded before acting on it, so a restart does not ask again.
	rx.persist(context.WithoutCancel(ctx), row)
	return rec.Decision == workflow.RecoverRetry
}

// runRecovery runs the recovery agent and returns its outputs.
func (rx *runExec) runRecovery(ctx context.Context, st *workflow.StepSpec, row *store.StepRun, env expr.Env, attempt, n int, failure error, prior []workflow.Recovery) (map[string]any, error) {
	penv := expr.Env{}
	for k, v := range env {
		if k != "secrets" {
			penv[k] = v
		}
	}
	var prompt strings.Builder
	prompt.WriteString(recoveryInstructions)
	if strings.TrimSpace(st.Recover.Prompt) != "" {
		extra, err := expr.RenderString(st.Recover.Prompt, penv)
		if err != nil {
			return nil, fmt.Errorf("recover.prompt: %w", err)
		}
		prompt.WriteString("\n\n## Instructions from the workflow\n\n" + extra)
	}
	var d strings.Builder
	fmt.Fprintf(&d, "workflow: %s\nstep: %s (%s)\nattempt: %d of %d\nerror: %s\n", rx.run.WorkflowName, st.ID, st.Kind(), attempt, st.Retry+1+retriesGranted(row), failure)
	if st.Command != "" {
		fmt.Fprintf(&d, "command: %s\n", st.Command)
	}
	if st.Uses != "" {
		fmt.Fprintf(&d, "action: %s\n", st.Uses)
	}
	for i, p := range prior {
		fmt.Fprintf(&d, "earlier recovery %d after attempt %d: %s %s %s\n", i+1, p.Attempt, p.Decision, p.Note, p.Error)
	}
	if tail := rx.logTail(row.LogPath, maxUntrusted); tail != "" {
		d.WriteString("\nlog of the failed attempt (its end):\n" + tail)
	}
	prompt.WriteString("\n\n## The failed step\n\n" + origin.Wrap(rx.run.WorkflowName+"/"+st.ID+"/failure", rx.redact.RedactString(d.String())))
	release, err := rx.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return rx.agentRun(ctx, recoveryStep(st), row, env, recoveryAttemptBase+n, false, prompt.String())
}

// logTail is the last n bytes of a log file ("" when there is none).
func (rx *runExec) logTail(path string, n int64) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path) // #nosec G304 -- the engine's own log path
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err == nil && fi.Size() > n {
		if _, err := f.Seek(fi.Size()-n, io.SeekStart); err != nil {
			return ""
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, n))
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return string(b)
}
