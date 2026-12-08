package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"icaro/internal/apiclient"
)

// botPoll is how often `bot send --wait` asks how a delivery is doing.
var botPoll = time.Second

// botInboxCmds are the commands on a bot's inbox and threads (ADR 0052).
func botInboxCmds(opts *Options) []*cobra.Command {
	return []*cobra.Command{botSendCmd(opts), botThreadsCmd(opts), botThreadCmd(opts), botInboxCmd(opts),
		botCancelCmd(opts), botRetryCmd(opts), botCloseCmd(opts)}
}

func botSendCmd(opts *Options) *cobra.Command {
	var req apiclient.SendBotMessageRequest
	var wait, asJSON bool
	send := &cobra.Command{
		Use:   "send NAME TEXT|- [--thread ID|new] [--title TEXT] [--wait]",
		Short: "Send a bot a message, in its main thread, a new thread or one you name",
		Long: "Send a bot a message. It goes to the bot's main thread, to a new task thread with --thread new, or to\n" +
			"the open thread you name. \"-\" reads the message from stdin. The bot answers in a turn of that thread;\n" +
			"messages that arrive while one runs are answered together in its next turn. With --wait, the command\n" +
			"waits for the turn to end and prints the reply.",
		Example: "  icaro bot send billing \"Download this month's invoices\" --thread new --wait\n" +
			"  git log -5 | icaro bot send support -",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			text := args[1]
			if text == "-" {
				b, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				text = string(b)
			}
			req.Text = text
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			res, err := c.SendBotMessage(cmd.Context(), args[0], req)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if !wait {
				if asJSON {
					return PrintJSON(out, res)
				}
				fmt.Fprintf(out, "sent to bot %s in thread %s as delivery %s\n", args[0], threadName(&res.Thread), res.Delivery.ID)
				return nil
			}
			d, err := waitDelivery(cmd.Context(), c, args[0], res.Delivery.ID)
			if err != nil {
				return err
			}
			if asJSON {
				err = PrintJSON(out, d)
			} else if d.Reply != nil {
				fmt.Fprintln(out, strings.TrimRight(d.Reply.Body, "\n"))
			}
			if err == nil && d.Status != apiclient.DeliveryCompleted {
				err = fmt.Errorf("delivery %s %s: %s", d.ID, d.Status, orDash(d.Error))
			}
			return err
		},
	}
	f := send.Flags()
	f.StringVar(&req.Thread, "thread", "", "thread to send to: a thread ID, or new for a new task thread (default: main)")
	f.StringVar(&req.Title, "title", "", "title of the new thread (default: the message's first line)")
	f.BoolVar(&wait, "wait", false, "wait for the bot's turn to end and print its reply")
	f.BoolVar(&asJSON, "json", false, "print JSON")
	return send
}

// waitDelivery polls a delivery until it ends.
func waitDelivery(ctx context.Context, c *apiclient.Client, bot, id string) (*apiclient.BotDelivery, error) {
	for {
		d, err := c.GetBotDelivery(ctx, bot, id)
		if err != nil {
			return nil, err
		}
		if apiclient.DeliveryEnded(d.Status) {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(botPoll):
		}
	}
}

func botThreadsCmd(opts *Options) *cobra.Command {
	var all, asJSON bool
	threads := &cobra.Command{
		Use:   "threads NAME",
		Short: "List a bot's threads, the main one first (closed ones with --all)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			ts, err := c.ListBotThreads(cmd.Context(), args[0], all)
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), ts)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tKIND\tSTATUS\tTITLE\tOPENED BY\tLAST ACTIVITY")
			for _, t := range ts {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Kind, t.Status, orDash(t.Title), orDash(t.OpenedBy), t.LastActivityAt.Local().Format("2006-01-02 15:04"))
			}
			return tw.Flush()
		},
	}
	threads.Flags().BoolVar(&all, "all", false, "include closed threads")
	threads.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return threads
}

func botThreadCmd(opts *Options) *cobra.Command {
	var asJSON bool
	thread := &cobra.Command{
		Use:   "thread NAME THREAD",
		Short: "Show a bot's thread with its last messages and how each delivery went (THREAD may be main)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			t, err := c.GetBotThread(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return PrintJSON(out, t)
			}
			fmt.Fprintf(out, "thread %s  kind=%s  status=%s  opened by %s\n", threadName(&t.BotThread), t.Kind, t.Status, orDash(t.OpenedBy))
			for _, m := range t.Messages {
				head := m.CreatedAt.Local().Format("2006-01-02 15:04") + "  " + messageFrom(args[0], &m)
				if d := m.Delivery; d != nil {
					head += "  [" + d.ID + " " + d.Status + "]"
					if d.Error != "" {
						head += " " + d.Error
					}
				}
				fmt.Fprintf(out, "\n%s\n", head)
				for _, line := range strings.Split(strings.TrimRight(m.Body, "\n"), "\n") {
					fmt.Fprintf(out, "  %s\n", line)
				}
			}
			return nil
		},
	}
	thread.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return thread
}

func botInboxCmd(opts *Options) *cobra.Command {
	var f apiclient.BotDeliveryFilter
	var asJSON bool
	inbox := &cobra.Command{
		Use:   "inbox NAME [--status S,...] [--thread ID] [--limit N]",
		Short: "List a bot's deliveries, newest first: the messages it acts on and how each went",
		Long: "List a bot's deliveries, newest first. A delivery is one message the bot acts on; it is queued,\n" +
			"starting, running, completed, failed, interrupted (the daemon restarted during its turn) or cancelled.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			ds, err := c.ListBotDeliveries(cmd.Context(), args[0], f)
			if err != nil {
				return err
			}
			if asJSON {
				return PrintJSON(cmd.OutOrStdout(), ds)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSTATUS\tTHREAD\tFROM\tCREATED\tMESSAGE")
			for _, d := range ds {
				from, text := "-", "-"
				if m := d.Message; m != nil {
					from, text = messageFrom(args[0], m), oneLine(m.Body, 60)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, d.Status, d.ThreadID, from, d.CreatedAt.Local().Format("2006-01-02 15:04"), text)
			}
			return tw.Flush()
		},
	}
	fl := inbox.Flags()
	fl.StringSliceVar(&f.Statuses, "status", nil, "only deliveries with these statuses (comma-separated or repeated)")
	fl.StringVar(&f.Thread, "thread", "", "only deliveries of this thread")
	fl.IntVar(&f.Limit, "limit", 0, "show at most N deliveries (default 50, at most 500)")
	fl.BoolVar(&asJSON, "json", false, "print JSON")
	return inbox
}

func botCancelCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel NAME DELIVERY",
		Short: "Cancel a queued delivery, or stop the turn a running one is in",
		Long: "Cancel a queued delivery, or stop the turn a running one is in. Stopping a turn cancels every\n" +
			"delivery merged into it. A cancelled delivery can be posted again with icaro bot retry.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			d, err := c.CancelBotDelivery(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "delivery %s is %s\n", d.ID, d.Status)
			return nil
		},
	}
}

func botRetryCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "retry NAME DELIVERY",
		Short: "Post a failed, interrupted or cancelled delivery's message again, as a new delivery",
		Long: "Post a failed, interrupted or cancelled delivery's message again, in the same thread, as a new\n" +
			"delivery. Bots never retry on their own: a turn may already have acted before it ended.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			res, err := c.RetryBotDelivery(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "posted delivery %s again as %s in thread %s\n", args[1], res.Delivery.ID, threadName(&res.Thread))
			return nil
		},
	}
}

func botCloseCmd(opts *Options) *cobra.Command {
	var yes bool
	closeCmd := &cobra.Command{
		Use:   "close NAME THREAD",
		Short: "Close a task thread: its queued deliveries are cancelled and its running turn stops",
		Long: "Close a bot's task thread. Its queued deliveries are cancelled, its running turn is stopped, and it\n" +
			"takes no more messages. The main thread never closes. Idle task threads close on their own after\n" +
			"bots.thread_idle_close.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(), "Close thread "+args[1]+" of bot "+args[0]+" and cancel its queued messages?")
				if err != nil || !ok {
					return err
				}
			}
			c, err := opts.Client(cmd.Context())
			if err != nil {
				return err
			}
			t, err := c.CloseBotThread(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "closed thread %s of bot %s\n", threadName(t), args[0])
			return nil
		},
	}
	closeCmd.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return closeCmd
}

// threadName is a thread's ID with its title.
func threadName(t *apiclient.BotThread) string {
	if t.Title == "" {
		return t.ID
	}
	return fmt.Sprintf("%s (%s)", t.ID, t.Title)
}

// messageFrom says who wrote a message: the person, the bot itself for
// a reply, or the origin.
func messageFrom(bot string, m *apiclient.BotMessage) string {
	switch {
	case m.Role == apiclient.BotMessageReply:
		return bot
	case m.Actor != "" && strings.HasPrefix(m.Origin, "bot:"):
		return m.Actor + " (bot)"
	case m.Actor != "":
		return m.Actor
	}
	return m.Origin
}

// oneLine is s's first line, cut to n runes.
func oneLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i]) + " …"
	}
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	if s == "" {
		return "-"
	}
	return s
}
