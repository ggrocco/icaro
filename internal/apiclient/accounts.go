package apiclient

import (
	"context"
	"net/http"
	"net/url"
)

// ListUsers lists the user accounts (admin).
func (c *Client) ListUsers(ctx context.Context) ([]User, error) {
	var out struct {
		Users []User `json:"users"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/users", nil, &out)
	return out.Users, err
}

// CreateUser creates a pending user and returns their enrollment link.
func (c *Client) CreateUser(ctx context.Context, in NewUser) (*UserCreated, error) {
	var out UserCreated
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/users", in, &out)
	return &out, err
}

// GetUser returns one user.
func (c *Client) GetUser(ctx context.Context, name string) (*User, error) {
	var out User
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/users/"+url.PathEscape(name), nil, &out)
	return &out, err
}

// UpdateUser changes a user's scope or display name.
func (c *Client) UpdateUser(ctx context.Context, name string, in UserUpdate) (*User, error) {
	var out User
	err := c.doJSON(ctx, http.MethodPatch, "/api/v1/users/"+url.PathEscape(name), in, &out)
	return &out, err
}

// DisableUser disables a user and ends their sessions.
func (c *Client) DisableUser(ctx context.Context, name string) (*User, error) {
	var out User
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/users/"+url.PathEscape(name)+"/disable", nil, &out)
	return &out, err
}

// EnableUser re-enables a disabled user.
func (c *Client) EnableUser(ctx context.Context, name string) (*User, error) {
	var out User
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/users/"+url.PathEscape(name)+"/enable", nil, &out)
	return &out, err
}

// ResetUser removes a user's passkeys, TOTP, recovery codes and sessions
// and returns a new enrollment link.
func (c *Client) ResetUser(ctx context.Context, name string) (*UserCreated, error) {
	var out UserCreated
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/users/"+url.PathEscape(name)+"/reset", nil, &out)
	return &out, err
}

// DeleteUser removes a user.
func (c *Client) DeleteUser(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/users/"+url.PathEscape(name), nil, nil)
}
