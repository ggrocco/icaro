package service

import (
	"icaro/internal/creds"
	"icaro/internal/store"
	"icaro/internal/workflow"
	"icaro/internal/workflow/events"
)

// The names below are the service layer's vocabulary for its transports
// (internal/api, ADR 0045): the types they serialize and the constants
// they match on. They are aliases, so the JSON is the domain's own.

// Token is an authenticated API principal.
type Token = store.APIToken

// API token scopes, weakest first.
const (
	ScopeRead  = store.ScopeRead
	ScopeWrite = store.ScopeWrite
	ScopeAdmin = store.ScopeAdmin
)

// Workflow statuses.
const (
	WorkflowActive   = store.WorkflowActive
	WorkflowDisabled = store.WorkflowDisabled
)

// Issue is one validation finding; Issues is a list of them.
type (
	Issue  = workflow.Issue
	Issues = workflow.Issues
)

// WorkflowSchemaJSON is the JSON Schema of a workflow document.
func WorkflowSchemaJSON() []byte { return workflow.SchemaJSON() }

// Event is a run event; EventSubscription is a run's event feed.
type (
	Event             = events.Event
	EventSubscription = events.Subscription
)

// Run event types.
const (
	EventRun  = events.TypeRun
	EventStep = events.TypeStep
	EventLog  = events.TypeLog
)

// AgentProfileInfo is a profile agent steps may use, with its harness's
// declared params (ADR 0037).
type AgentProfileInfo struct {
	Name    string        `json:"name"`
	Agent   string        `json:"agent"`
	Default bool          `json:"default,omitempty"`
	Params  []creds.Param `json:"params"`
}

// AgentProfileInfos describes profiles for clients and agents.
func AgentProfileInfos(ps []workflow.AgentProfile) []AgentProfileInfo {
	out := make([]AgentProfileInfo, 0, len(ps))
	for i, p := range ps {
		info := AgentProfileInfo{Name: p.Name, Agent: p.Agent, Default: i == 0, Params: []creds.Param{}}
		if a, err := creds.LookupAgent(p.Agent); err == nil {
			if st, err := a.Step(); err == nil {
				info.Params = st.Params
			}
		}
		out = append(out, info)
	}
	return out
}

// AgentProfileInfos describes the profiles agent steps may use.
func (s *Service) AgentProfileInfos() []AgentProfileInfo { return AgentProfileInfos(s.AgentProfiles()) }
