package apiclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Bot status moves (MoveBot).
const (
	BotPause   = "pause"
	BotResume  = "resume"
	BotArchive = "archive"
)

// ListBots returns bots by name; archived ones only with all.
func (c *Client) ListBots(ctx context.Context, all bool) ([]Bot, error) {
	path := "/api/v1/bots"
	if all {
		path += "?all=true"
	}
	var out struct {
		Bots []Bot `json:"bots"`
	}
	return out.Bots, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

// CreateBot creates a bot.
func (c *Client) CreateBot(ctx context.Context, req CreateBotRequest) (*Bot, error) {
	var out Bot
	return &out, c.doJSON(ctx, http.MethodPost, "/api/v1/bots", req, &out)
}

// GetBot returns a bot by name or id.
func (c *Client) GetBot(ctx context.Context, name string) (*Bot, error) {
	var out Bot
	return &out, c.doJSON(ctx, http.MethodGet, "/api/v1/bots/"+url.PathEscape(name), nil, &out)
}

// UpdateBot changes a bot's editable fields.
func (c *Client) UpdateBot(ctx context.Context, name string, req UpdateBotRequest) (*Bot, error) {
	var out Bot
	return &out, c.doJSON(ctx, http.MethodPatch, "/api/v1/bots/"+url.PathEscape(name), req, &out)
}

// MoveBot pauses, resumes or archives a bot (BotPause, BotResume,
// BotArchive).
func (c *Client) MoveBot(ctx context.Context, name, action string) (*Bot, error) {
	var out Bot
	return &out, c.doJSON(ctx, http.MethodPost, "/api/v1/bots/"+url.PathEscape(name)+"/"+url.PathEscape(action), nil, &out)
}

// DeleteBot removes a bot.
func (c *Client) DeleteBot(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/bots/"+url.PathEscape(name), nil, nil)
}

// ResetBotLogin removes the agent's login from a bot's home layer, so the
// profile's current login applies at its next start.
func (c *Client) ResetBotLogin(ctx context.Context, name string) (*BotLoginReset, error) {
	var out BotLoginReset
	return &out, c.doJSON(ctx, http.MethodPost, "/api/v1/bots/"+url.PathEscape(name)+"/reset-login", nil, &out)
}

// GetBotComputer returns a bot's computer (ADR 0053).
func (c *Client) GetBotComputer(ctx context.Context, name string) (*BotComputer, error) {
	var out BotComputer
	return &out, c.doJSON(ctx, http.MethodGet, botPath(name, "computer"), nil, &out)
}

// StopBotComputer stops a bot's computer; its browser profile stays.
func (c *Client) StopBotComputer(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodPost, botPath(name, "computer", "stop"), nil, nil)
}

// ResetBotComputer stops a bot's computer and wipes its browser profile.
func (c *Client) ResetBotComputer(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodPost, botPath(name, "computer", "reset"), nil, nil)
}

// ListBotTabs lists every thread's tabs on a bot's computer, as they were
// opened (ADR 0054).
func (c *Client) ListBotTabs(ctx context.Context, name string) ([]BotTab, error) {
	var out struct {
		Tabs []BotTab `json:"tabs"`
	}
	return out.Tabs, c.doJSON(ctx, http.MethodGet, botPath(name, "computer", "tabs"), nil, &out)
}

// BotBrowserLog returns the last lines of a bot's browser log, oldest
// first: limit of them (0 for the daemon's default), only thread's when
// thread is set.
func (c *Client) BotBrowserLog(ctx context.Context, name string, limit int, thread string) ([]BrowserLogLine, error) {
	q := url.Values{}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if thread != "" {
		q.Set("thread", thread)
	}
	path := botPath(name, "computer", "log")
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Lines []BrowserLogLine `json:"lines"`
	}
	return out.Lines, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

// GetBotTakeover returns a bot computer's open takeover: a person's
// control lease or the bot's request for one; nil when there is none
// (ADR 0056).
func (c *Client) GetBotTakeover(ctx context.Context, name string) (*Takeover, error) {
	var out struct {
		Takeover *Takeover `json:"takeover"`
	}
	if err := c.doJSON(ctx, http.MethodGet, botPath(name, "computer", "takeover"), nil, &out); err != nil {
		return nil, err
	}
	return out.Takeover, nil
}

// ReturnBotTakeover hands a bot's computer back: the delivery that asked
// for a person continues.
func (c *Client) ReturnBotTakeover(ctx context.Context, name string) (*Takeover, error) {
	var out Takeover
	return &out, c.doJSON(ctx, http.MethodPost, botPath(name, "computer", "takeover", "return"), nil, &out)
}

// CancelBotTakeover ends a bot computer's takeover and cancels the
// delivery that asked for it.
func (c *Client) CancelBotTakeover(ctx context.Context, name string) (*Takeover, error) {
	var out Takeover
	return &out, c.doJSON(ctx, http.MethodPost, botPath(name, "computer", "takeover", "cancel"), nil, &out)
}

// botPath is a bot's API path, with more segments appended escaped.
func botPath(name string, more ...string) string {
	p := "/api/v1/bots/" + url.PathEscape(name)
	for _, m := range more {
		p += "/" + url.PathEscape(m)
	}
	return p
}

// SendBotMessage posts a person's message to a bot.
func (c *Client) SendBotMessage(ctx context.Context, name string, req SendBotMessageRequest) (*BotSendResult, error) {
	var out BotSendResult
	return &out, c.doJSON(ctx, http.MethodPost, botPath(name, "messages"), req, &out)
}

// ListBotThreads returns a bot's threads, the main one first; closed ones
// only with all.
func (c *Client) ListBotThreads(ctx context.Context, name string, all bool) ([]BotThread, error) {
	path := botPath(name, "threads")
	if all {
		path += "?all=true"
	}
	var out struct {
		Threads []BotThread `json:"threads"`
	}
	return out.Threads, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

// GetBotThread returns a bot's thread with its last messages.
func (c *Client) GetBotThread(ctx context.Context, name, thread string) (*BotThreadDetail, error) {
	var out BotThreadDetail
	return &out, c.doJSON(ctx, http.MethodGet, botPath(name, "threads", thread), nil, &out)
}

// CloseBotThread closes a bot's task thread.
func (c *Client) CloseBotThread(ctx context.Context, name, thread string) (*BotThread, error) {
	var out BotThread
	return &out, c.doJSON(ctx, http.MethodPost, botPath(name, "threads", thread, "close"), nil, &out)
}

// BotDeliveryFilter selects deliveries; empty fields match all.
type BotDeliveryFilter struct {
	Thread   string // one bot's listing only
	Statuses []string
	Origins  []string // person, bot or workflow
	Limit    int
}

// query encodes f.
func (f BotDeliveryFilter) query() string {
	q := url.Values{}
	if f.Thread != "" {
		q.Set("thread", f.Thread)
	}
	if len(f.Statuses) > 0 {
		q.Set("status", strings.Join(f.Statuses, ","))
	}
	if len(f.Origins) > 0 {
		q.Set("origin", strings.Join(f.Origins, ","))
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// ListBotDeliveries returns a bot's deliveries, newest first, with their
// messages.
func (c *Client) ListBotDeliveries(ctx context.Context, name string, f BotDeliveryFilter) ([]BotDelivery, error) {
	var out struct {
		Deliveries []BotDelivery `json:"deliveries"`
	}
	return out.Deliveries, c.doJSON(ctx, http.MethodGet, botPath(name, "deliveries")+f.query(), nil, &out)
}

// ListAllBotDeliveries returns every bot's deliveries, newest first, each
// with its bot's name and message.
func (c *Client) ListAllBotDeliveries(ctx context.Context, f BotDeliveryFilter) ([]BotDelivery, error) {
	var out struct {
		Deliveries []BotDelivery `json:"deliveries"`
	}
	return out.Deliveries, c.doJSON(ctx, http.MethodGet, "/api/v1/bot-deliveries"+f.query(), nil, &out)
}

// GetBotDelivery returns one of a bot's deliveries with its message and
// reply.
func (c *Client) GetBotDelivery(ctx context.Context, name, id string) (*BotDelivery, error) {
	var out BotDelivery
	return &out, c.doJSON(ctx, http.MethodGet, botPath(name, "deliveries", id), nil, &out)
}

// CancelBotDelivery cancels a queued or running delivery.
func (c *Client) CancelBotDelivery(ctx context.Context, name, id string) (*BotDelivery, error) {
	var out BotDelivery
	return &out, c.doJSON(ctx, http.MethodPost, botPath(name, "deliveries", id, "cancel"), nil, &out)
}

// RetryBotDelivery posts a failed, interrupted or cancelled delivery's
// message again.
func (c *Client) RetryBotDelivery(ctx context.Context, name, id string) (*BotSendResult, error) {
	var out BotSendResult
	return &out, c.doJSON(ctx, http.MethodPost, botPath(name, "deliveries", id, "retry"), nil, &out)
}
