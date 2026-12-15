package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"icaro/internal/mcp"
	"icaro/internal/store"
)

// ToolBrowserHandoff asks a person to take over one of the bot's tabs
// (ADR 0056).
const ToolBrowserHandoff = "browser_handoff"

// MaxHandoffMessage caps what a handoff asks of the person, in runes.
const MaxHandoffMessage = 500

// handoffNote is what the agent is told once a person has been asked.
const handoffNote = "A person has been asked to help with this tab. End your turn now."

// Handoff asks a person to take control of one of the caller's tabs: it
// brings the tab to the front of the screen and files a takeover request
// for the caller's turn, which the turn's end then parks as waiting
// (ADR 0056). The message says what the person should do; it is the
// agent's text, so the secrets the daemon knows are redacted from it.
func (b *Browsers) Handoff(ctx context.Context, c Caller, tab, message string) (*Takeover, error) {
	message = strings.TrimSpace(message)
	switch {
	case message == "":
		return nil, errors.New("say what the person should do in message")
	case utf8.RuneCountInString(message) > MaxHandoffMessage || !utf8.ValidString(message):
		return nil, fmt.Errorf("message must be UTF-8 text of at most %d characters", MaxHandoffMessage)
	case strings.ContainsFunc(message, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }):
		return nil, errors.New("message must be plain text")
	}
	if c.Owner.Kind != store.ComputerOwnerBot || c.Delivery == "" {
		return nil, errors.New("browser_handoff works only inside one of your turns")
	}
	if _, err := b.call(ctx, c, &browserOp{name: ToolBrowserHandoff, tab: tab, run: opFront}, b.o.CallTimeout); err != nil {
		return nil, err
	}
	row, err := b.o.Store.GetComputerByOwner(ctx, c.Owner.Kind, c.Owner.ID)
	if err != nil {
		return nil, err
	}
	t := &store.TakeoverRow{ComputerID: row.ID, RequestedBy: c.Owner.ID, DeliveryID: c.Delivery, Tab: tab,
		Message: b.redactor(ctx).RedactString(message)}
	if err := b.o.Store.RequestTakeover(ctx, t); errors.Is(err, store.ErrConflict) {
		return nil, fmt.Errorf("%w: a person already has, or was already asked to take, this computer; wait for them, or end your turn", ErrHeld)
	} else if err != nil {
		return nil, err
	}
	return toTakeover(t), nil
}

// opFront brings the op's tab to the front of the screen.
func opFront(ctx context.Context, x *opEnv) (any, error) {
	return nil, x.c.Call(ctx, "", "Target.activateTarget", map[string]any{"targetId": x.tab.Target}, nil)
}

// registerHandoffTool adds browser_handoff to the bot tools.
func registerHandoffTool(add func(name, title, desc, schema string, ann *mcp.Annotations, h func(ctx context.Context, c Caller, args json.RawMessage) (*mcp.ToolResult, error)),
	b *Browsers) {
	add(ToolBrowserHandoff, "Ask a person to take over", "Ask a person to take control of one of your tabs, for what you cannot or "+
		"must not do yourself: a CAPTCHA, a sign-in that needs their device, a payment they must confirm. The tab comes to the "+
		"front of your computer's screen and the person sees your message. Then end your turn: this request waits for them, "+
		"and when they hand the browser back you get a new turn, in which you take a fresh snapshot and continue. "+
		"While they hold it, every browser tool is refused with person_has_control.",
		fmt.Sprintf(`{"type":"object","additionalProperties":false,"required":["tab","message"],"properties":{
  "tab":{"type":"string"},
  "message":{"type":"string","maxLength":%d,"description":"What the person should do, in a sentence or two."}}}`, MaxHandoffMessage),
		&mcp.Annotations{ReadOnlyHint: mcp.Bool(false), DestructiveHint: mcp.Bool(false), OpenWorldHint: mcp.Bool(false)},
		func(ctx context.Context, c Caller, args json.RawMessage) (*mcp.ToolResult, error) {
			var in struct {
				Tab     string `json:"tab"`
				Message string `json:"message"`
			}
			if err := mcp.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			_, err := b.Handoff(ctx, c, in.Tab, in.Message)
			b.record(ctx, c, LogLine{Tool: ToolBrowserHandoff, Tab: in.Tab, Outcome: outcome(err)})
			if err != nil {
				return nil, err
			}
			return mcp.TextResult(handoffNote), nil
		})
}
