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
	Computer     string    `json:"computer,omitempty"`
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
	Computer     string `json:"computer,omitempty"`
}

// UpdateBotRequest changes a bot's editable fields; a nil field is left as
// it is.
// It mirrors the JSON of bots.UpdateRequest.
type UpdateBotRequest struct {
	DisplayName  *string `json:"display_name,omitempty"`
	Description  *string `json:"description,omitempty"`
	Profile      *string `json:"profile,omitempty"`
	Instructions *string `json:"instructions,omitempty"`
	// Computer names a computer profile; "" removes the bot's computer.
	Computer *string `json:"computer,omitempty"`
}

// BotComputer is a bot's computer (ADR 0053).
// It mirrors the JSON of computer.Computer.
type BotComputer struct {
	ID        string `json:"id"`
	OwnerKind string `json:"owner_kind"`
	OwnerID   string `json:"owner_id"`
	Profile   string `json:"profile"`
	Status    string `json:"status"`
	Runtime   string `json:"runtime,omitempty"`
	Image     string `json:"image,omitempty"`
	Error     string `json:"error,omitempty"`
	// Preview is the preview address a session's computer reaches.
	Preview    string     `json:"preview,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// BotTab is a tab on a bot's computer, as its panel lists it.
// It mirrors the JSON of computer.Tab.
type BotTab struct {
	Tab    string `json:"tab"`
	Title  string `json:"title,omitempty"`
	Origin string `json:"origin,omitempty"`
	URL    string `json:"url,omitempty"`
	// State is open, closed or fenced.
	State     string    `json:"state"`
	Thread    string    `json:"thread,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// BrowserLogLine is one line of a bot's browser log, redacted as it was
// written (ADR 0054). It mirrors the JSON of computer.LogLine.
type BrowserLogLine struct {
	Time     time.Time `json:"time"`
	Delivery string    `json:"delivery,omitempty"`
	Thread   string    `json:"thread,omitempty"`
	Tool     string    `json:"tool"`
	Tab      string    `json:"tab,omitempty"`
	Origin   string    `json:"origin,omitempty"`
	Target   string    `json:"target,omitempty"`
	Text     string    `json:"text,omitempty"`
	Step     int       `json:"step,omitempty"`
	Outcome  string    `json:"outcome"`
}

// Takeover is a computer's control lease, held by one person's viewer
// connection, or a bot's browser_handoff request for one (ADR 0056).
// It mirrors the JSON of computer.Takeover.
type Takeover struct {
	ID          string     `json:"id,omitempty"`
	RequestedBy string     `json:"requested_by,omitempty"`
	Delivery    string     `json:"delivery,omitempty"`
	Tab         string     `json:"tab,omitempty"`
	Message     string     `json:"message,omitempty"`
	Actor       string     `json:"actor,omitempty"`
	Status      string     `json:"status"`
	Outcome     string     `json:"outcome,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
}

// BotLoginReset is what a login reset changed in a bot's home layer.
// It mirrors the JSON of bots.LoginReset.
type BotLoginReset struct {
	Changed []string `json:"changed"`
}

// BotThread is one conversation of a bot (ADR 0052).
// It mirrors the JSON of bots.Thread.
type BotThread struct {
	ID             string    `json:"id"`
	BotID          string    `json:"bot_id"`
	Kind           string    `json:"kind"`
	Title          string    `json:"title,omitempty"`
	Key            string    `json:"key,omitempty"`
	OpenedBy       string    `json:"opened_by,omitempty"`
	Status         string    `json:"status"`
	ConversationID string    `json:"conversation_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	LastActivityAt time.Time `json:"last_activity_at"`
}

// BotMessage is text posted to a bot's thread (role in) or its reply.
// It mirrors the JSON of bots.Message.
type BotMessage struct {
	ID          string       `json:"id"`
	ThreadID    string       `json:"thread_id"`
	Role        string       `json:"role"`
	Body        string       `json:"body"`
	Attachments []string     `json:"attachments,omitempty"`
	ReplyTo     string       `json:"reply_to,omitempty"`
	Origin      string       `json:"origin"`
	Actor       string       `json:"actor,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	Delivery    *BotDelivery `json:"delivery,omitempty"`
}

// BotDelivery is one inbound message a bot acts on.
// It mirrors the JSON of bots.Delivery.
type BotDelivery struct {
	ID    string `json:"id"`
	BotID string `json:"bot_id"`
	// Bot is the bot's name, in a listing across bots.
	Bot              string      `json:"bot,omitempty"`
	ThreadID         string      `json:"thread_id"`
	MessageID        string      `json:"message_id"`
	Status           string      `json:"status"`
	Error            string      `json:"error,omitempty"`
	ReplyMessageID   string      `json:"reply_message_id,omitempty"`
	TurnID           string      `json:"turn_id,omitempty"`
	ParentDeliveryID string      `json:"parent_delivery_id,omitempty"`
	RootDeliveryID   string      `json:"root_delivery_id"`
	Depth            int         `json:"depth"`
	CreatedAt        time.Time   `json:"created_at"`
	ClaimedAt        *time.Time  `json:"claimed_at,omitempty"`
	StartedAt        *time.Time  `json:"started_at,omitempty"`
	FinishedAt       *time.Time  `json:"finished_at,omitempty"`
	Message          *BotMessage `json:"message,omitempty"`
	Reply            *BotMessage `json:"reply,omitempty"`
}

// BotThreadDetail is a thread with its last messages.
// It mirrors the JSON of bots.ThreadDetail.
type BotThreadDetail struct {
	BotThread
	Messages []BotMessage `json:"messages"`
}

// SendBotMessageRequest posts a person's message to a bot.
// It mirrors the JSON of bots.SendRequest.
type SendBotMessageRequest struct {
	Text   string `json:"text"`
	Thread string `json:"thread,omitempty"`
	Title  string `json:"title,omitempty"`
}

// BotSendResult is what a send posted.
// It mirrors the JSON of bots.SendResult.
type BotSendResult struct {
	Thread   BotThread   `json:"thread"`
	Message  BotMessage  `json:"message"`
	Delivery BotDelivery `json:"delivery"`
}
