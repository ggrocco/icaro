package apiclient

import (
	"context"
	"net/http"
	"time"
)

// UpdateStatus is what the daemon knows about releases, its update policy
// and how it was installed (ADR 0060).
// It mirrors the JSON of updatesvc.Status.
type UpdateStatus struct {
	Current     string    `json:"current"`
	Latest      string    `json:"latest,omitempty"`
	Available   bool      `json:"available"`
	NotesURL    string    `json:"notes_url,omitempty"`
	CheckedAt   time.Time `json:"checked_at,omitzero"`
	LastSuccess time.Time `json:"last_success,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
	Skipped     string    `json:"skipped,omitempty"`
	Failed      string    `json:"failed,omitempty"`
	// Pending is the version staged and waiting to be swapped in, since
	// PendingSince; Waiting says what for.
	Pending      string    `json:"pending,omitempty"`
	PendingSince time.Time `json:"pending_since,omitzero"`
	Waiting      string    `json:"waiting,omitempty"`
	// Manual is set when the latest release must be installed by hand.
	Manual      bool                `json:"manual,omitempty"`
	LastInstall UpdateInstallRecord `json:"last_install,omitzero"`
	Policy      UpdatePolicy        `json:"policy"`
	Install     UpdateInstall       `json:"install"`
}

// UpdateInstallRecord is the outcome of the daemon's last install.
// It mirrors the JSON of update.InstallRecord.
type UpdateInstallRecord struct {
	Version string    `json:"version"`
	From    string    `json:"from,omitempty"`
	Outcome string    `json:"outcome"`
	Error   string    `json:"error,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// UpdatePolicy is the daemon's update settings.
// It mirrors the JSON of updatesvc.Policy.
type UpdatePolicy struct {
	Auto    string `json:"auto"`
	Channel string `json:"channel"`
	Checks  bool   `json:"checks"`
	Window  string `json:"window,omitempty"`
}

// UpdateInstall is how the daemon's binary was installed.
// It mirrors the JSON of update.Install.
type UpdateInstall struct {
	Mode    string `json:"mode"`
	Command string `json:"command,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// UpdateStatus returns the daemon's update state.
func (c *Client) UpdateStatus(ctx context.Context) (*UpdateStatus, error) {
	var out UpdateStatus
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/update", nil, &out)
	return &out, err
}

// CheckUpdate asks the daemon to check the release source now.
func (c *Client) CheckUpdate(ctx context.Context) (*UpdateStatus, error) {
	var out UpdateStatus
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/update/check", nil, &out)
	return &out, err
}

// InstallUpdate asks the daemon to install the newest release now. The
// daemon restarts once the new binary takes over.
func (c *Client) InstallUpdate(ctx context.Context) (*UpdateStatus, error) {
	var out UpdateStatus
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/update/install", nil, &out)
	return &out, err
}

// SkipUpdate stops the daemon offering version; "" clears the skip.
func (c *Client) SkipUpdate(ctx context.Context, version string) (*UpdateStatus, error) {
	var out UpdateStatus
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/update/skip", map[string]string{"version": version}, &out)
	return &out, err
}
