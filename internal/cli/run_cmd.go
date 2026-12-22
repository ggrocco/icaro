package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
)

func newRunCmd(opts *Options) *cobra.Command {
	var sets []string
	var triggerJSON, triggerFile string
	var wait, asJSON, noPrompt bool
	cmd := &cobra.Command{
		Use:   "run NAME",
		Short: "Start a workflow run manually",
		Long: `Start a workflow run manually. The run's ${{ trigger.* }} payload comes
from --trigger-json/--trigger-file and --set key=value; any field the
workflow requires that is still missing is prompted for on a terminal.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			trigger := map[string]any{}
			switch {
			case triggerFile != "":
				b, err := readInputArg(triggerFile)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(b, &trigger); err != nil {
					return fmt.Errorf("--trigger-file: %w", err)
				}
			case triggerJSON != "":
				if err := json.Unmarshal([]byte(triggerJSON), &trigger); err != nil {
					return fmt.Errorf("--trigger-json: %w", err)
				}
			}
			for _, kv := range sets {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return fmt.Errorf("--set %q: want key=value", kv)
				}
				trigger[k] = parseValue(v)
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			info, err := c.GetWorkflow(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			var missing []string
			for _, f := range info.TriggerFields.Required {
				if _, ok := trigger[f]; !ok {
					missing = append(missing, f)
				}
			}
			if len(missing) > 0 {
				if noPrompt || !console.isTerminal(os.Stdin) {
					return fmt.Errorf("workflow %s needs trigger field(s) %s (pass --set %s=<value>)", info.Name, strings.Join(missing, ", "), missing[0])
				}
				if err := prompt(cmd.InOrStdin(), cmd.ErrOrStderr(), missing, trigger); err != nil {
					return err
				}
			}
			run, err := c.Run(cmd.Context(), args[0], trigger)
			if err != nil {
				return err
			}
			if !wait {
				if asJSON {
					return PrintJSON(cmd.OutOrStdout(), run)
				}
				printRun(cmd.OutOrStdout(), run)
				return nil
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "run %s queued; streaming logs\n", run.ID)
			out := cmd.OutOrStdout()
			if asJSON {
				out = io.Discard
			}
			final, err := followRun(cmd.Context(), c, run.ID, "", out)
			if err != nil {
				return err
			}
			if asJSON {
				if err := PrintJSON(cmd.OutOrStdout(), final); err != nil {
					return err
				}
			} else {
				printRun(cmd.ErrOrStderr(), final)
			}
			// The exit status says whether the run succeeded, in both
			// output modes, so scripts can rely on it.
			if final.Status != "succeeded" {
				return &ExitError{Code: 1}
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&sets, "set", nil, "trigger field key=value (repeatable; numbers/booleans/JSON are parsed)")
	cmd.Flags().StringVar(&triggerJSON, "trigger-json", "", "trigger payload as a JSON object")
	cmd.Flags().StringVar(&triggerFile, "trigger-file", "", "trigger payload from a JSON file (- for stdin)")
	cmd.Flags().BoolVar(&noPrompt, "no-prompt", false, "fail instead of prompting for missing trigger fields")
	cmd.Flags().BoolVar(&wait, "wait", false, "stream logs and wait for the run to finish (exit 1 unless it succeeds)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// parseValue turns "3", "true" or `{"a":1}` into typed values; anything
// else stays a string.
func parseValue(v string) any {
	var out any
	if err := json.Unmarshal([]byte(v), &out); err == nil {
		switch out.(type) {
		case float64, bool, map[string]any, []any:
			return out
		}
	}
	return v
}

func prompt(in io.Reader, out io.Writer, fields []string, trigger map[string]any) error {
	sc := bufio.NewScanner(in)
	for _, f := range fields {
		fmt.Fprintf(out, "trigger.%s: ", f)
		if !sc.Scan() {
			return errors.New("no input for trigger." + f)
		}
		trigger[f] = parseValue(strings.TrimSpace(sc.Text()))
	}
	return nil
}

// followRun streams a run's logs (one step, or all when step is "") until
// it ends, then returns its final state.
func followRun(ctx context.Context, c *apiclient.Client, runID, step string, w io.Writer) (*apiclient.Run, error) {
	var final *apiclient.Run
	hinted := map[string]bool{}
	err := c.Events(ctx, runID, true, func(ev apiclient.Event) bool {
		switch ev.Name {
		case "snapshot":
			// Say once what a run waits for, and how to decide it.
			var run apiclient.Run
			if json.Unmarshal(ev.Data, &run) != nil {
				break
			}
			for _, st := range run.Steps {
				if a := st.Approval; a != nil && a.Decision == "" && st.Status == "waiting" && !hinted[st.ID] && (step == "" || st.ID == step) {
					hinted[st.ID] = true
					fmt.Fprintf(w, "[%s] waiting for approval: %s\n[%s] decide with: icaro runs approve %s %s (or reject ... --comment WHY)\n",
						st.ID, a.Message, st.ID, run.ID, st.ID)
				}
				if a := st.Await; a != nil && a.State == "waiting" && !hinted[st.ID] && (step == "" || st.ID == step) {
					hinted[st.ID] = true
					fmt.Fprintf(w, "[%s] waiting for %s.%s with key %q until %s\n[%s] resolve by hand with: icaro runs deliver %s %s --payload FILE\n",
						st.ID, a.Integration, a.Event, a.Key, a.Deadline, st.ID, run.ID, st.ID)
				}
			}
		case "log":
			var le struct {
				Step string `json:"step"`
				Line string `json:"line"`
			}
			if json.Unmarshal(ev.Data, &le) == nil && (step == "" || le.Step == step) {
				if step == "" {
					fmt.Fprintf(w, "[%s] %s\n", le.Step, le.Line)
				} else {
					fmt.Fprintln(w, le.Line)
				}
			}
		case "end":
			var run apiclient.Run
			if json.Unmarshal(ev.Data, &run) == nil {
				final = &run
			}
		case "resync":
			return false
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if final == nil {
		// The stream ended early (resync); fall back to polling.
		return c.WaitRun(ctx, runID, 0)
	}
	return final, nil
}

func writePrefixed(w io.Writer, prefix string, b []byte) {
	for _, line := range bytes.SplitAfter(b, []byte("\n")) {
		if len(line) > 0 {
			fmt.Fprintf(w, "[%s] %s", prefix, line)
			if line[len(line)-1] != '\n' {
				fmt.Fprintln(w)
			}
		}
	}
}

func triggerSummary(ts []apiclient.TriggerSpec) string {
	var out []string
	for _, t := range ts {
		switch {
		case t.Type == apiclient.TriggerCron:
			out = append(out, "cron("+t.Cron+")")
		case t.Type != "":
			out = append(out, t.Type)
		default:
			out = append(out, t.Integration+":"+t.Event)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return "manual"
	}
	return strings.Join(out, ",")
}

func printRun(w io.Writer, run *apiclient.Run) {
	fmt.Fprintf(w, "run %s  workflow=%s v%d  status=%s  trigger=%s\n", run.ID, run.Workflow, run.Version, run.Status, run.TriggerKind)
	if run.ConcurrencyKey != "" {
		fmt.Fprintf(w, "concurrency key: %s\n", run.ConcurrencyKey)
	}
	if run.ParentRunID != "" {
		// A child of a call step (ADR 0038).
		fmt.Fprintf(w, "called by run %s (root %s, depth %d)\n", run.ParentRunID, run.RootRunID, run.Depth)
	}
	if out := compactJSON(run.Outputs); out != "" && out != "{}" && out != "null" {
		fmt.Fprintf(w, "outputs: %s\n", out)
	}
	if run.Error != "" {
		fmt.Fprintf(w, "error: %s\n", run.Error)
	}
	defer printChecks(w, run.Checks)
	if len(run.Steps) == 0 {
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  STEP\tNEEDS\tSTATUS\tATTEMPT\tEXIT\tOUTPUTS\tERROR")
	for _, st := range run.Steps {
		exit := "-"
		if st.ExitCode != nil {
			exit = strconv.Itoa(*st.ExitCode)
		}
		out := compactJSON(st.Outputs)
		if len(out) > 60 {
			out = out[:57] + "..."
		}
		needs := strings.Join(st.Needs, ",")
		if needs == "" {
			needs = "-"
		}
		id := st.ID
		if st.Finally {
			id += " (finally)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%d\t%s\t%s\t%s\n", id, needs, st.Status, st.Attempt, exit, out, st.Error)
	}
	_ = tw.Flush()
	for _, st := range run.Steps {
		for i, r := range st.Recoveries {
			fmt.Fprintf(w, "  %s recovery %d after attempt %d: %s", st.ID, i+1, r.Attempt, r.Decision)
			if r.Note != "" {
				fmt.Fprintf(w, "  note=%q", r.Note)
			}
			if r.Error != "" {
				fmt.Fprintf(w, "  error=%q", r.Error)
			}
			if r.LogAttempt > 0 {
				fmt.Fprintf(w, "  log: icaro runs logs %s %s --attempt %d", run.ID, st.ID, r.LogAttempt)
			}
			fmt.Fprintln(w)
		}
		if st.Agent != nil {
			printAgentStep(w, st.ID, st.Agent)
		}
		if st.Call != nil {
			printCallStep(w, st.ID, st.Call)
		}
		if st.Bot != nil {
			printBotStep(w, st.ID, st.Bot)
		}
		if a := st.Await; a != nil {
			fmt.Fprintf(w, "  %s awaits %s.%s key=%q  state=%s  deadline=%s", st.ID, a.Integration, a.Event, a.Key, a.State, a.Deadline)
			if a.DeliveryID != "" {
				fmt.Fprintf(w, "  delivery=%s", a.DeliveryID)
			}
			if a.Actor != "" {
				fmt.Fprintf(w, "  by=%s", a.Actor)
			}
			fmt.Fprintln(w)
		}
	}
}

// printChecks shows the commit checks a run reports (ADR 0061).
func printChecks(w io.Writer, checks []apiclient.RunCheck) {
	if len(checks) == 0 {
		return
	}
	fmt.Fprintln(w, "\nchecks:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  CHECK\tVIA\tSTATE\tNOTE")
	for _, c := range checks {
		state, note := c.State, ""
		switch {
		case c.Off != "":
			state, note = "off", c.Off
		case c.Error != "":
			note = fmt.Sprintf("last report failed (%d attempts): %s", c.Attempts, c.Error)
		default:
			note = c.Note
		}
		if c.URL != "" {
			note = strings.TrimSpace(note + " " + c.URL)
		}
		if state == "" {
			state = "pending"
		}
		fmt.Fprintf(tw, "  %s\t%s.%s\t%s\t%s\n", c.Name, c.Integration, c.Reporter, state, note)
	}
	_ = tw.Flush()
}

// printCallStep shows the child run a call step started (ADR 0038).
func printCallStep(w io.Writer, id string, c *apiclient.CallStep) {
	if c.RunID == "" {
		fmt.Fprintf(w, "\ncall step %s: workflow %s, not started\n", id, c.Workflow)
		return
	}
	fmt.Fprintf(w, "\ncall step %s: workflow %s v%d, child run %s (%s)\n  icaro runs get %s\n", id, c.Workflow, c.Version, c.RunID, c.Status, c.RunID)
}

// printBotStep shows the delivery a bot step posted (ADR 0052).
func printBotStep(w io.Writer, id string, b *apiclient.BotStep) {
	if b.DeliveryID == "" {
		fmt.Fprintf(w, "\nbot step %s: bot %s, not posted\n", id, b.Bot)
		return
	}
	fmt.Fprintf(w, "\nbot step %s: bot %s, delivery %s (%s)\n", id, b.Bot, b.DeliveryID, b.Status)
	if b.ThreadID != "" {
		fmt.Fprintf(w, "  icaro bot thread %s %s\n", b.Bot, b.ThreadID)
	}
}

func compactJSON(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) == nil {
		return b.String()
	}
	return string(raw)
}

// printAgentStep shows what ran an agent step and what it used (ADR 0037).
func printAgentStep(w io.Writer, id string, a *apiclient.AgentStep) {
	cli := a.CLI
	if cli == "" {
		cli = "?"
	}
	fmt.Fprintf(w, "\nagent step %s: profile %s (%s)", id, a.Profile, cli)
	if a.ImageDigest != "" {
		fmt.Fprintf(w, ", image %s", a.ImageDigest)
	}
	fmt.Fprintln(w)
	if len(a.Params) > 0 {
		keys := make([]string, 0, len(a.Params))
		for k := range a.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var ps []string
		for _, k := range keys {
			ps = append(ps, fmt.Sprintf("%s=%v", k, a.Params[k]))
		}
		fmt.Fprintf(w, "  params: %s\n", strings.Join(ps, " "))
	}
	if !a.Memory {
		fmt.Fprintln(w, "  memory: off")
	}
	u := a.Usage
	if u.Input+u.Output+u.CacheRead+u.CacheWrite > 0 {
		fmt.Fprintf(w, "  tokens: %d input, %d output", u.Input+u.CacheRead, u.Output)
		if u.CostUSD != nil {
			fmt.Fprintf(w, ", ~$%.4f (estimate)", *u.CostUSD)
		}
		fmt.Fprintln(w)
	}
	if a.Prompt != "" {
		fmt.Fprintln(w, "  prompt:")
		for _, l := range strings.Split(strings.TrimRight(a.Prompt, "\n"), "\n") {
			fmt.Fprintln(w, "    "+l)
		}
	}
}
