package apiclient

import "time"

// VaultGrant lets the sessions of a profile (in one project, when Project
// is set) read an entry.
// It mirrors the JSON of vault.Grant.
type VaultGrant struct {
	Profile   string    `json:"profile"`
	Project   string    `json:"project,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

// VaultInfo describes a vault entry without its values.
// It mirrors the JSON of vault.Info.
type VaultInfo struct {
	Name      string       `json:"name"`
	Kind      string       `json:"kind"`
	URL       string       `json:"url,omitempty"`
	Fields    []string     `json:"fields"`
	Grants    []VaultGrant `json:"grants,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
	CreatedBy string       `json:"created_by,omitempty"`
}

// VaultAuditRecord is one row of the vault's audit trail.
// It mirrors the JSON of vault.AuditRecord.
type VaultAuditRecord struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Action    string    `json:"action"`
	Entry     string    `json:"entry,omitempty"`
	Field     string    `json:"field,omitempty"`
	Principal string    `json:"principal,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Profile   string    `json:"profile,omitempty"`
	Project   string    `json:"project,omitempty"`
	Outcome   string    `json:"outcome"`
	Reason    string    `json:"reason,omitempty"`
}
