package apiclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"icaro/internal/vault"
)

// VaultEntry is the body of a vault write (values travel only this way,
// from the operator to the daemon).
type VaultEntry struct {
	Kind   string            `json:"kind"`
	URL    string            `json:"url,omitempty"`
	Fields map[string]string `json:"fields"`
}

// VaultAuditQuery narrows VaultAudit.
type VaultAuditQuery struct {
	Entry, Session, Action string
	Since                  time.Time
	Limit                  int
}

// ListVault returns every vault entry's metadata and grants.
func (c *Client) ListVault(ctx context.Context) ([]vault.Info, error) {
	var out struct {
		Entries []vault.Info `json:"entries"`
	}
	return out.Entries, c.doJSON(ctx, http.MethodGet, "/api/v1/vault", nil, &out)
}

// SetVault creates or replaces a vault entry.
func (c *Client) SetVault(ctx context.Context, name string, e VaultEntry) error {
	return c.doJSON(ctx, http.MethodPut, "/api/v1/vault/"+url.PathEscape(name), e, nil)
}

// DeleteVault removes a vault entry and its grants.
func (c *Client) DeleteVault(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/vault/"+url.PathEscape(name), nil, nil)
}

// GrantVault adds (or, with add false, removes) a grant on an entry.
func (c *Client) GrantVault(ctx context.Context, name, profile, project string, add bool) error {
	method := http.MethodPut
	if !add {
		method = http.MethodDelete
	}
	return c.doJSON(ctx, method, "/api/v1/vault/"+url.PathEscape(name)+"/grants", map[string]string{"profile": profile, "project": project}, nil)
}

// VaultAudit returns vault audit rows, newest first.
func (c *Client) VaultAudit(ctx context.Context, q VaultAuditQuery) ([]vault.AuditRecord, error) {
	v := url.Values{}
	for k, s := range map[string]string{"entry": q.Entry, "session": q.Session, "action": q.Action} {
		if s != "" {
			v.Set(k, s)
		}
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	path := "/api/v1/vault/audit"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out struct {
		Audit []vault.AuditRecord `json:"audit"`
	}
	return out.Audit, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}
