package apiclient

import "time"

// Bot is a persistent agent identity (ADR 0051).
// It mirrors the JSON of bots.Bot.
type Bot struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	DisplayName  string    `json:"display_name,omitempty"`
	Description  string    `json:"description,omitempty"`
	Profile      string    `json:"profile"`
	Instructions string    `json:"instructions,omitempty"`
	Status       string    `json:"status"`
	CreatedBy    string    `json:"created_by,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CreateBotRequest creates a bot.
// It mirrors the JSON of bots.CreateRequest.
type CreateBotRequest struct {
	Name         string `json:"name"`
	DisplayName  string `json:"display_name,omitempty"`
	Description  string `json:"description,omitempty"`
	Profile      string `json:"profile"`
	Instructions string `json:"instructions,omitempty"`
}

// UpdateBotRequest changes a bot's editable fields; a nil field is left as
// it is.
// It mirrors the JSON of bots.UpdateRequest.
type UpdateBotRequest struct {
	DisplayName  *string `json:"display_name,omitempty"`
	Description  *string `json:"description,omitempty"`
	Profile      *string `json:"profile,omitempty"`
	Instructions *string `json:"instructions,omitempty"`
}

// BotLoginReset is what a login reset changed in a bot's home layer.
// It mirrors the JSON of bots.LoginReset.
type BotLoginReset struct {
	Changed []string `json:"changed"`
}
