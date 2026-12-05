package apiclient

import (
	"context"
	"net/http"
	"net/url"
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
