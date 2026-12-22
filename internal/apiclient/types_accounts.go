package apiclient

import "time"

// User is a user account (ADR 0062).
// It mirrors the JSON of accounts.User.
type User struct {
	Name          string     `json:"name"`
	DisplayName   string     `json:"display_name,omitempty"`
	Scope         string     `json:"scope"`
	Status        string     `json:"status"`
	CreatedAt     time.Time  `json:"created_at"`
	LastLoginAt   *time.Time `json:"last_login_at,omitempty"`
	LockedUntil   *time.Time `json:"locked_until,omitempty"`
	Passkeys      int        `json:"passkeys"`
	TOTP          bool       `json:"totp"`
	RecoveryCodes int        `json:"recovery_codes"`
}

// NewUser creates a user.
// It mirrors the JSON of accounts.NewUser.
type NewUser struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Scope       string `json:"scope"`
}

// UserUpdate changes a user; nil fields stay as they are.
// It mirrors the JSON of accounts.Update.
type UserUpdate struct {
	Scope       *string `json:"scope,omitempty"`
	DisplayName *string `json:"display_name,omitempty"`
}

// UserCreated is a new or reset user with their single-use enrollment link.
// It mirrors the JSON of accountsvc.Created.
type UserCreated struct {
	User       *User  `json:"user"`
	EnrollCode string `json:"enroll_code"`
	EnrollURL  string `json:"enroll_url"`
	ExpiresIn  int    `json:"expires_in_seconds"`
}
