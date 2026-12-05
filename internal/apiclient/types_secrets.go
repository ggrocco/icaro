package apiclient

import (
	"time"
)

// Secret describes a secret without its value. It is the only shape any API
// or MCP tool returns.
// It mirrors the JSON of secrets.Info.
type Secret struct {
	Name      string    `json:"name"`
	Hosts     []string  `json:"hosts"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
