package apiclient

import (
	"time"
)

// Host is one host as the API shows it; it never carries the token.
// It mirrors the JSON of hosts.Host.
type Host struct {
	Alias string `json:"alias"`
	Label string `json:"label"`
	// URL is the remote daemon's base URL; empty for the local host.
	URL   string `json:"url,omitempty"`
	Local bool   `json:"local,omitempty"`
	// Principal and Scope are who the token signed in as.
	Principal  string     `json:"principal,omitempty"`
	Scope      string     `json:"scope,omitempty"`
	SignedInAt *time.Time `json:"signed_in_at,omitempty"`
}

// HostListing is the workflows of every host, local first, then remote hosts
// by alias, each host's workflows by name. A host that failed is in Hosts
// with its error and contributes no workflows.
// It mirrors the JSON of hosts.Listing.
type HostListing struct {
	Workflows []HostWorkflow `json:"workflows"`
	Hosts     []HostResult   `json:"hosts"`
}

// HostLogin is a sign-in request.
// It mirrors the JSON of hosts.Login.
type HostLogin struct {
	Alias string `json:"alias"`
	Label string `json:"label"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// HostWorkflow is a workflow with the host it lives on.
// It mirrors the JSON of hosts.Workflow.
type HostWorkflow struct {
	*Workflow
	// Host is the alias and HostLabel the label of the workflow's host.
	Host      string `json:"host"`
	HostLabel string `json:"host_label"`
	// Ref is the workflow's host-qualified reference, alias:name.
	Ref string `json:"ref"`
	// UIURL opens the workflow in its host's web UI; empty for local
	// workflows, which the caller's own UI shows.
	UIURL string `json:"ui_url,omitempty"`
}

// HostResult is how one host answered a listing.
// It mirrors the JSON of hosts.HostResult.
type HostResult struct {
	Host
	Workflows int    `json:"workflows"`
	Error     string `json:"error,omitempty"`
}
