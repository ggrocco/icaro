package apiclient

// WorkflowEvent describes an integration trigger event.
// It mirrors the JSON of workflow.EventInfo.
type WorkflowEvent struct {
	Integration string   `json:"integration"`
	Event       string   `json:"event"`
	Description string   `json:"description,omitempty"`
	Fields      []string `json:"fields"`
}

// WorkflowAction describes an integration action for validation and for
// rendering forms (compiled from its manifest, ADR 0007).
// It mirrors the JSON of workflow.ActionInfo.
type WorkflowAction struct {
	Ref         string                   `json:"ref"`
	Description string                   `json:"description,omitempty"`
	Inputs      map[string]WorkflowInput `json:"inputs"`
	Outputs     []string                 `json:"outputs"`
	Hosts       []string                 `json:"hosts"`
}

// TriggerSpec is either a builtin trigger (Type manual|cron) or an
// integration trigger (Integration + Event).
// It mirrors the JSON of workflow.TriggerSpec.
type TriggerSpec struct {
	Type        string `json:"type,omitempty"`
	Cron        string `json:"cron,omitempty"`
	Integration string `json:"integration,omitempty"`
	Event       string `json:"event,omitempty"`
	Filter      string `json:"filter,omitempty"`
}

// WorkflowInput is one typed action input.
// It mirrors the JSON of workflow.InputInfo.
type WorkflowInput struct {
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	Default     any    `json:"default,omitempty"`
}
