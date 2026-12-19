package apiclient

import "time"

// CredentialInfo is a stored integration credential, never its value.
// It mirrors the JSON of integration.CredentialInfo.
type CredentialInfo struct {
	Name        string   `json:"name"`
	Integration string   `json:"integration"`
	Hosts       []string `json:"hosts"`
	UpdatedAt   string   `json:"updated_at"`
}

// CredentialPlan says where a new credential may be sent.
// It mirrors the JSON of integration.CredentialPlan.
type CredentialPlan struct {
	Secret string   `json:"secret"`
	Hosts  []string `json:"hosts"`
	// Webhook is true for a webhook verification secret: it is never sent
	// anywhere, so it gets no host binding.
	Webhook bool `json:"webhook"`
}

// Delivery is the API view of a delivery record.
// It mirrors the JSON of integration.DeliveryInfo.
type Delivery struct {
	ID          string              `json:"id"`
	Integration string              `json:"integration"`
	DeliveryKey string              `json:"delivery_key"`
	Workflow    string              `json:"workflow,omitempty"`
	Method      string              `json:"method"`
	Headers     map[string][]string `json:"headers,omitempty"`
	Query       string              `json:"query,omitempty"`
	Body        string              `json:"body,omitempty"`
	BodySize    int64               `json:"body_size"`
	BodySHA256  string              `json:"body_sha256,omitempty"`
	// BodyTruncated marks a body stored only as a prefix (rejected).
	BodyTruncated bool             `json:"body_truncated,omitempty"`
	Verified      bool             `json:"verified"`
	VerifyError   string           `json:"verify_error,omitempty"`
	Status        string           `json:"status"`
	Error         string           `json:"error,omitempty"`
	Events        []EventResult    `json:"events"`
	Results       []WorkflowResult `json:"results"`
	RedeliveryOf  string           `json:"redelivery_of,omitempty"`
	ReceivedAt    string           `json:"received_at"`
}

// Integration is the API view of a loaded integration.
// It mirrors the JSON of integration.IntegrationInfo.
type Integration struct {
	IntegrationSummary
	Pack        string                    `json:"pack"`
	File        string                    `json:"file"`
	Shadows     bool                      `json:"shadows_builtin,omitempty"`
	EventsFull  map[string]WorkflowEvent  `json:"event_details,omitempty"`
	ActionsFull map[string]WorkflowAction `json:"action_details,omitempty"`
	// ReportersFull are the manifest's checks reporters (ADR 0061).
	ReportersFull map[string]WorkflowReporter `json:"reporter_details,omitempty"`
	Manifest      string                      `json:"manifest,omitempty"`
}

// DeliveryOutcome summarizes a processed delivery.
// It mirrors the JSON of integration.Outcome.
type DeliveryOutcome struct {
	DeliveryID string           `json:"delivery_id"`
	Status     string           `json:"status"`
	Error      string           `json:"error,omitempty"`
	Duplicate  string           `json:"duplicate_of,omitempty"`
	Events     []EventResult    `json:"events"`
	Results    []WorkflowResult `json:"results"`
}

// IntegrationStatus is the hub's health: packs, load errors, shadow warnings and
// webhook secrets that subscribed workflows still need.
// It mirrors the JSON of integration.Status.
type IntegrationStatus struct {
	Packs          []PackStatus `json:"packs"`
	Warnings       []string     `json:"warnings,omitempty"`
	Errors         []LoadError  `json:"errors,omitempty"`
	MissingSecrets []string     `json:"missing_webhook_secrets,omitempty"`
	LoadedAt       string       `json:"loaded_at"`
}

// EventResult is one matched event.
// It mirrors the JSON of integration.EventResult.
type EventResult struct {
	Event   string         `json:"event"`
	Payload map[string]any `json:"payload,omitempty"`
	Error   string         `json:"error,omitempty"`
	// Resumed lists the await steps this event resumed (ADR 0032).
	Resumed []ResumedStep `json:"resumed,omitempty"`
}

// WorkflowResult is what happened for one subscribed workflow.
// It mirrors the JSON of integration.WorkflowResult.
type WorkflowResult struct {
	Workflow     string `json:"workflow"`
	Event        string `json:"event"`
	Trigger      int    `json:"trigger"`
	Filtered     bool   `json:"filtered,omitempty"`
	RunID        string `json:"run_id,omitempty"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
	Skipped      string `json:"skipped,omitempty"`
	Error        string `json:"error,omitempty"`
	RerunOf      string `json:"rerun_of,omitempty"`
}

// IntegrationSummary lists what one manifest can do.
// It mirrors the JSON of integration.IntegrationSummary.
type IntegrationSummary struct {
	Name           string   `json:"name"`
	Description    string   `json:"description,omitempty"`
	Hosts          []string `json:"hosts"`
	Auth           []string `json:"auth"`
	Verify         string   `json:"verify,omitempty"`
	Events         []string `json:"events"`
	Actions        []string `json:"actions"`
	ShadowsBuiltin bool     `json:"shadows_builtin,omitempty"`
}

// PackStatus describes one pack.
// It mirrors the JSON of integration.PackStatus.
type PackStatus struct {
	Name         string      `json:"name"`
	Dir          string      `json:"dir,omitempty"`
	ReadOnly     bool        `json:"read_only"`
	Remote       string      `json:"remote,omitempty"`
	Head         string      `json:"head,omitempty"`
	Integrations []string    `json:"integrations"`
	Errors       []LoadError `json:"errors,omitempty"`
}

// LoadError is a manifest that failed to load.
// It mirrors the JSON of integration.LoadError.
type LoadError struct {
	Pack   string          `json:"pack"`
	File   string          `json:"file"`
	Error  string          `json:"error"`
	Issues []ManifestIssue `json:"issues,omitempty"`
	// ServingLastGood is true when an earlier valid version stays loaded.
	ServingLastGood bool `json:"serving_last_good"`
}

// ResumedStep is an await step a delivered event resumed.
// It mirrors the JSON of integration.ResumedStep.
type ResumedStep struct {
	Workflow string `json:"workflow"`
	RunID    string `json:"run_id"`
	Step     string `json:"step"`
}

// ManifestIssue is one manifest problem, addressed by JSON Pointer (same shape as
// workflow issues so every surface shows them alike).
// It mirrors the JSON of integration.Issue.
type ManifestIssue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// GitHubAppFlow is a GitHub App Manifest flow (ADR 0041).
type GitHubAppFlow struct {
	ID            string         `json:"id"`
	Integration   string         `json:"integration"`
	StartURL      string         `json:"start_url"`
	ExpiresAt     time.Time      `json:"expires_at"`
	Status        string         `json:"status"`
	Error         string         `json:"error,omitempty"`
	WebhookActive bool           `json:"webhook_active"`
	App           *GitHubAppInfo `json:"app,omitempty"`
}

// GitHubAppInfo is a configured GitHub App's public facts.
type GitHubAppInfo struct {
	AppID      string `json:"app_id"`
	Slug       string `json:"slug,omitempty"`
	Owner      string `json:"owner,omitempty"`
	HTMLURL    string `json:"html_url,omitempty"`
	InstallURL string `json:"install_url,omitempty"`
}

// GitHubAppBegin starts a GitHub App Manifest flow.
type GitHubAppBegin struct {
	Integration string `json:"integration"`
	Org         string `json:"org"`
	Name        string `json:"name"`
}

// GitHubInstallation is a recorded GitHub App installation.
type GitHubInstallation struct {
	ID                  int64  `json:"id"`
	Account             string `json:"account"`
	TargetType          string `json:"target_type,omitempty"`
	RepositorySelection string `json:"repository_selection,omitempty"`
	Suspended           bool   `json:"suspended"`
	Removed             bool   `json:"removed"`
}

// GitHubTokenError is the GitHub App provider's last token failure.
type GitHubTokenError struct {
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// GitHubAppStatus is the GitHub App side of an integration: the auth its
// actions use (app, token or none), the App and its installations.
type GitHubAppStatus struct {
	Integration    string               `json:"integration"`
	Mode           string               `json:"mode"`
	Host           string               `json:"host"`
	AppID          string               `json:"app_id,omitempty"`
	App            *GitHubAppInfo       `json:"app,omitempty"`
	Installations  []GitHubInstallation `json:"installations"`
	LastTokenError *GitHubTokenError    `json:"last_token_error,omitempty"`
	WebBase        string               `json:"web_base"`
}
