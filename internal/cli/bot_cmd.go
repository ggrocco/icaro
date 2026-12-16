package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
)

func init() { register(newBotCmd) }

func newBotCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "bot",
		Short: "Manage bots: persistent agents with their own identity, instructions and profile",
		Long: "A bot is a persistent agent identity (ADR 0051): a name, standing instructions, and a profile from\n" +
			"bots.profiles that it runs under. Bots are off until the operator lists at least one profile there.\n" +
			"Only people manage bots; no agent tool can create, change or delete one.",
	}
	cmd.AddCommand(botCreateCmd(opts), botListCmd(opts), botShowCmd(opts), botEditCmd(opts),
		botMoveCmd(opts, apiclient.BotPause, "Stop a bot claiming work; running turns finish and its queue is kept"),
		botMoveCmd(opts, apiclient.BotResume, "Let a paused bot claim work again"),
		botMoveCmd(opts, apiclient.BotArchive, "Stop a bot and its container for good and make it read-only; its history is kept"),
		botRmCmd(opts), botResetLoginCmd(opts), botComputerCmd(opts))
	cmd.AddCommand(botInboxCmds(opts)...)
	return cmd
}

// botText reads a bot's instructions from --instructions or from
// --instructions-file ("-" is stdin).
func botText(cmd *cobra.Command, text, file string) (string, bool, error) {
	switch {
	case text != "" && file != "":
		return "", false, errors.New("give --instructions or --instructions-file, not both")
	case file == "-":
		b, err := io.ReadAll(cmd.InOrStdin())
		return string(b), true, err
	case file != "":
		b, err := os.ReadFile(file) //nolint:gosec // a path the user named on the command line
		return string(b), true, err
	}
	return text, cmd.Flags().Changed("instructions"), nil
}

func botCreateCmd(opts *Options) *cobra.Command {
	var req apiclient.CreateBotRequest
	var file string
	create := &cobra.Command{
		Use:   "create NAME --profile P [--computer C] [--display-name TEXT] [--description TEXT] [--instructions TEXT | --instructions-file FILE]",
		Short: "Create a bot under a profile listed in bots.profiles",
		Example: "  icaro bot create billing --profile claude --display-name Billing \\\n" +
			"    --description \"Downloads vendor invoices\" --instructions-file billing.md",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if req.Profile == "" {
				return errors.New("--profile is required (one of bots.profiles)")
			}
			text, _, err := botText(cmd, req.Instructions, file)
			if err != nil {
				return err
			}
			req.Name, req.Instructions = args[0], text
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			b, err := c.CreateBot(cmd.Context(), req)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created bot %s (%s) under profile %s\n", b.Name, b.ID, b.Profile)
			return nil
		},
	}
	f := create.Flags()
	f.StringVar(&req.Profile, "profile", "", "profile the bot runs under (one of bots.profiles)")
	f.StringVar(&req.Computer, "computer", "", "computer profile of the bot's own browser (one of computers.profiles)")
	f.StringVar(&req.DisplayName, "display-name", "", "name shown in the UI")
	f.StringVar(&req.Description, "description", "", "one line other bots and people see")
	f.StringVar(&req.Instructions, "instructions", "", "standing instructions")
	f.StringVar(&file, "instructions-file", "", "read the standing instructions from FILE (- for stdin)")
	return create
}

func botListCmd(opts *Options) *cobra.Command {
	var all, asJSON bool
	list := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List bots (archived ones with --all)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			bs, err := c.ListBots(cmd.Context(), all)
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), bs)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tSTATUS\tPROFILE\tDESCRIPTION\tUPDATED")
			for _, b := range bs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", b.Name, b.Status, b.Profile, orDash(b.Description), b.UpdatedAt.Local().Format("2006-01-02 15:04"))
			}
			return tw.Flush()
		},
	}
	list.Flags().BoolVar(&all, "all", false, "include archived bots")
	list.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return list
}

func botShowCmd(opts *Options) *cobra.Command {
	var asJSON bool
	show := &cobra.Command{
		Use:   "show NAME",
		Short: "Show a bot, with its instructions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			b, err := c.GetBot(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), b)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "name:         %s\nid:           %s\nstatus:       %s\nprofile:      %s\ncomputer:     %s\ndisplay name: %s\ndescription:  %s\ncreated:      %s by %s\nupdated:      %s\n",
				b.Name, b.ID, b.Status, b.Profile, orDash(b.Computer), orDash(b.DisplayName), orDash(b.Description),
				b.CreatedAt.Local().Format("2006-01-02 15:04"), orDash(b.CreatedBy), b.UpdatedAt.Local().Format("2006-01-02 15:04"))
			if b.Instructions != "" {
				fmt.Fprintf(out, "\ninstructions:\n%s\n", b.Instructions)
			}
			return nil
		},
	}
	show.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return show
}

func botEditCmd(opts *Options) *cobra.Command {
	var displayName, description, profile, computer, text, file string
	edit := &cobra.Command{
		Use:   "edit NAME [--profile P] [--computer C] [--display-name TEXT] [--description TEXT] [--instructions TEXT | --instructions-file FILE]",
		Short: "Change a bot's profile, computer, display name, description or instructions (its name never changes)",
		Long: "Change a bot's profile, computer, display name, description or instructions. Its name never changes.\n" +
			"A new profile stops the bot's container at once, ending a running turn, and a new computer profile\n" +
			"(--computer \"\" removes it) stops its computer; new instructions apply at the container's next start.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var req apiclient.UpdateBotRequest
			for flag, dst := range map[string]**string{"display-name": &req.DisplayName, "description": &req.Description, "profile": &req.Profile,
				"computer": &req.Computer} {
				if cmd.Flags().Changed(flag) {
					v, _ := cmd.Flags().GetString(flag)
					*dst = &v
				}
			}
			instr, changed, err := botText(cmd, text, file)
			if err != nil {
				return err
			}
			if changed {
				req.Instructions = &instr
			}
			if req == (apiclient.UpdateBotRequest{}) {
				return errors.New("nothing to change; give at least one of --profile, --computer, --display-name, --description, --instructions, --instructions-file")
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			b, err := c.UpdateBot(cmd.Context(), args[0], req)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "updated bot %s\n", b.Name)
			return nil
		},
	}
	f := edit.Flags()
	f.StringVar(&profile, "profile", "", "profile the bot runs under (one of bots.profiles)")
	f.StringVar(&computer, "computer", "", "computer profile of the bot's own browser (one of computers.profiles; \"\" removes it)")
	f.StringVar(&displayName, "display-name", "", "name shown in the UI")
	f.StringVar(&description, "description", "", "one line other bots and people see")
	f.StringVar(&text, "instructions", "", "standing instructions (replaces them)")
	f.StringVar(&file, "instructions-file", "", "read the standing instructions from FILE (- for stdin)")
	return edit
}

func botMoveCmd(opts *Options, action, short string) *cobra.Command {
	return &cobra.Command{
		Use:   action + " NAME",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			b, err := c.MoveBot(cmd.Context(), args[0], action)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "bot %s is %s\n", b.Name, b.Status)
			return nil
		},
	}
}

func botRmCmd(opts *Options) *cobra.Command {
	var yes bool
	rm := &cobra.Command{
		Use:   "rm NAME",
		Short: "Delete a bot with its container, home layer, transcripts and workspace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Delete bot "+args[0]+" with its transcripts and workspace?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.DeleteBot(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted bot %s\n", args[0])
			return nil
		},
	}
	rm.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return rm
}

func botResetLoginCmd(opts *Options) *cobra.Command {
	var yes bool
	reset := &cobra.Command{
		Use:   "reset-login NAME",
		Short: "Stop a bot and drop its own copy of the agent's login, so the profile's login applies",
		Long: "A bot's home layer keeps the token refreshes its agent CLI writes. When the bot reports that its\n" +
			"login expired, sign the profile in again (icaro login PROFILE), then reset the bot's login: its\n" +
			"container is stopped and the agent's credential files are removed from its layer, so its next\n" +
			"start uses the profile's login. Its transcripts and workspace stay.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Stop bot "+args[0]+" and reset its login?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			r, err := c.ResetBotLogin(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(r.Changed) == 0 {
				fmt.Fprintf(out, "bot %s had no login of its own; it uses the profile's\n", args[0])
				return nil
			}
			fmt.Fprintf(out, "reset the login of bot %s:\n", args[0])
			for _, f := range r.Changed {
				fmt.Fprintf(out, "  %s\n", f)
			}
			return nil
		},
	}
	reset.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return reset
}

// botComputerCmd groups the commands on a bot's computer (ADR 0053).
func botComputerCmd(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "computer",
		Short: "Show, stop or reset a bot's computer, and answer its requests for a person",
		Long: "A bot with a computer profile (--computer) has its own computer: a desktop and browser in a separate\n" +
			"container, network and egress proxy, which it drives only through the daemon's browser tools. It\n" +
			"starts on first use and stops after computers.idle_timeout; its browser profile, with the sites it\n" +
			"is signed in to, is kept until a reset.",
	}
	cmd.AddCommand(botComputerShowCmd(opts), botComputerStopCmd(opts), botComputerResetCmd(opts),
		botComputerTabsCmd(opts), botComputerLogCmd(opts),
		botTakeoverShowCmd(opts), botTakeoverReturnCmd(opts), botTakeoverCancelCmd(opts))
	return cmd
}

// botComputerTabsCmd lists a bot computer's tabs (ADR 0054).
func botComputerTabsCmd(opts *Options) *cobra.Command {
	var asJSON bool
	tabs := &cobra.Command{
		Use:   "tabs NAME",
		Short: "List the tabs on a bot's computer, every thread's",
		Long: "List the tabs on a bot's computer, as they were opened: each thread sees and drives only its own.\n" +
			"A closed tab reopens when its thread navigates it; a fenced one lost contact mid-action and stays\n" +
			"closed until its thread asks for it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			tabs, err := c.ListBotTabs(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), tabs)
			}
			printBotTabs(cmd.OutOrStdout(), args[0], tabs)
			return nil
		},
	}
	tabs.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return tabs
}

// printBotTabs prints a bot computer's tabs for people.
func printBotTabs(out io.Writer, bot string, tabs []apiclient.BotTab) {
	if len(tabs) == 0 {
		fmt.Fprintf(out, "the computer of bot %s has no tabs\n", bot)
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TAB\tTHREAD\tSTATE\tURL\tTITLE")
	for _, t := range tabs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.Tab, orDash(t.Thread), t.State, orDash(t.URL), orDash(t.Title))
	}
	_ = tw.Flush()
}

// botComputerLogCmd prints a bot's browser log (ADR 0054).
func botComputerLogCmd(opts *Options) *cobra.Command {
	var (
		asJSON bool
		limit  int
		thread string
	)
	log := &cobra.Command{
		Use:   "log NAME [--limit N] [--thread ID]",
		Short: "Show the last lines of a bot's browser log: what it did on which site",
		Long: "Show the last lines of a bot's browser log, oldest first: each browser tool the bot called, on which\n" +
			"tab and site, the element it acted on and how it went. Secrets were redacted as the log was written,\n" +
			"and typed text is kept only for fields that are not secret.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			lines, err := c.BotBrowserLog(cmd.Context(), args[0], limit, thread)
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), lines)
			}
			printBrowserLog(cmd.OutOrStdout(), args[0], lines)
			return nil
		},
	}
	log.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	log.Flags().IntVar(&limit, "limit", 0, "how many of the last lines (default 100, at most 500)")
	log.Flags().StringVar(&thread, "thread", "", "only this thread's lines")
	return log
}

// printBrowserLog prints browser log lines for people.
func printBrowserLog(out io.Writer, bot string, lines []apiclient.BrowserLogLine) {
	if len(lines) == 0 {
		fmt.Fprintf(out, "the browser log of bot %s is empty\n", bot)
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tTHREAD\tTOOL\tTAB\tSITE\tTARGET\tOUTCOME")
	for _, l := range lines {
		tool := l.Tool
		if l.Step > 0 {
			tool = fmt.Sprintf("%s (step %d)", tool, l.Step)
		}
		target := l.Target
		if l.Text != "" {
			target = strings.TrimSpace(target + " " + strconv.Quote(l.Text))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", l.Time.Local().Format("2006-01-02 15:04:05"), orDash(l.Thread), tool,
			orDash(l.Tab), orDash(l.Origin), orDash(target), l.Outcome)
	}
	_ = tw.Flush()
}

// botTakeoverShowCmd shows a bot computer's takeover (ADR 0056).
func botTakeoverShowCmd(opts *Options) *cobra.Command {
	var asJSON bool
	show := &cobra.Command{
		Use:   "takeover NAME",
		Short: "Show who has control of a bot's computer, or the bot's request for a person",
		Long: "Show who has control of a bot's computer, or the request its browser_handoff left: the bot waits,\n" +
			"like an approval, until a person takes control in the desktop viewer and returns it, or cancels it.\n" +
			"Taking control needs the viewer; returning and cancelling work here too.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			t, err := c.GetBotTakeover(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), t)
			}
			if t == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "nobody has control of the computer of bot %s, and it asked for no one\n", args[0])
				return nil
			}
			printTakeover(cmd.OutOrStdout(), t)
			return nil
		},
	}
	show.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return show
}

// printTakeover prints a takeover for people.
func printTakeover(out io.Writer, t *apiclient.Takeover) {
	switch t.Status {
	case apiclient.TakeoverRequested:
		fmt.Fprintf(out, "status:   waiting for a person (since %s)\n", t.CreatedAt.Local().Format("2006-01-02 15:04"))
	case apiclient.TakeoverActive:
		fmt.Fprintf(out, "status:   %s has control\n", t.Actor)
	default:
		fmt.Fprintf(out, "status:   %s (%s by %s)\n", t.Status, t.Outcome, orDash(t.Actor))
	}
	fmt.Fprintf(out, "delivery: %s\ntab:      %s\nmessage:  %s\n", orDash(t.Delivery), orDash(t.Tab), orDash(t.Message))
}

func botTakeoverReturnCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "return NAME",
		Short: "Hand a bot's computer back: the delivery that asked for a person continues",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			if _, err := c.ReturnBotTakeover(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "returned the computer of bot %s\n", args[0])
			return nil
		},
	}
}

func botTakeoverCancelCmd(opts *Options) *cobra.Command {
	var yes bool
	cancel := &cobra.Command{
		Use:   "cancel NAME",
		Short: "End a bot computer's takeover and cancel the delivery that asked for a person",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "End the takeover of bot "+args[0]+"'s computer and cancel the delivery that asked?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			if _, err := c.CancelBotTakeover(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "cancelled the takeover of bot %s's computer\n", args[0])
			return nil
		},
	}
	cancel.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return cancel
}

func botComputerShowCmd(opts *Options) *cobra.Command {
	var asJSON bool
	show := &cobra.Command{
		Use:   "show NAME",
		Short: "Show a bot's computer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			comp, err := c.GetBotComputer(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), comp)
			}
			printBotComputer(cmd.OutOrStdout(), comp)
			return nil
		},
	}
	show.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return show
}

// printBotComputer prints a bot's computer for people.
func printBotComputer(out io.Writer, comp *apiclient.BotComputer) {
	used := "-"
	if comp.LastUsedAt != nil {
		used = comp.LastUsedAt.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintf(out, "profile:   %s\nstatus:    %s\nruntime:   %s\nimage:     %s\nlast used: %s\n",
		comp.Profile, comp.Status, orDash(comp.Runtime), orDash(comp.Image), used)
	if comp.Error != "" {
		fmt.Fprintf(out, "last start failed: %s\n", comp.Error)
	}
}

func botComputerStopCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "stop NAME",
		Short: "Stop a bot's computer; its browser profile stays, and the next browser call starts it again",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.StopBotComputer(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stopped the computer of bot %s\n", args[0])
			return nil
		},
	}
}

func botComputerResetCmd(opts *Options) *cobra.Command {
	var yes bool
	reset := &cobra.Command{
		Use:   "reset NAME",
		Short: "Stop a bot's computer and wipe its browser profile: cookies, storage and signed-in sessions",
		Long: "Stop a bot's computer and wipe its browser profile: cookies, local storage and every site it is\n" +
			"signed in to. Its downloads stay. The next start uses the current computer image.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Stop the computer of bot "+args[0]+" and wipe its browser profile?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			if err := c.ResetBotComputer(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "reset the computer of bot %s\n", args[0])
			return nil
		},
	}
	reset.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return reset
}
