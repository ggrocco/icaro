package vault

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"icaro/internal/mcp"
)

// Tool names on session MCP servers.
const (
	ToolList = "vault_list"
	ToolGet  = "vault_get"
)

var listSchema = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)

var getSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name":  {"type": "string", "description": "Entry name, from vault_list."},
    "field": {"type": "string", "description": "Field to read, e.g. username, password or token (vault_list shows each entry's fields)."}
  },
  "required": ["name", "field"],
  "additionalProperties": false
}`)

// RegisterSessionTools adds vault_list and vault_get to a per-session MCP
// server (ADR 0047). Never register them on the host /mcp or an assistant
// server: they serve only callers whose identity is a session fixed by the
// socket, and the service refuses every other session kind anyway.
func RegisterSessionTools(s *mcp.Server, v *Service) {
	s.AddTool(mcp.Tool{
		Name:  ToolList,
		Title: "List vault entries",
		Description: "List the vault entries (logins, tokens, notes) this session may read: name, kind, URL and field names, never values. " +
			"Every call is recorded in Ícaro's vault audit log.",
		InputSchema: listSchema,
		Annotations: &mcp.Annotations{ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false)},
		Handler: func(ctx context.Context, args json.RawMessage) (*mcp.ToolResult, error) {
			if err := mcp.DecodeArgs(orEmptyArgs(args), &struct{}{}); err != nil {
				return nil, err
			}
			id, err := sessionCaller(ctx)
			if err != nil {
				return nil, err
			}
			out, err := v.ListForSession(ctx, id)
			if err != nil {
				return toolError(err)
			}
			return mcp.JSONResult(map[string]any{"entries": out}), nil
		},
	})
	s.AddTool(mcp.Tool{
		Name:  ToolGet,
		Title: "Read a vault field",
		Description: "Return one field of a vault entry (for example a website password to type into a login form, or an API token). " +
			"Use the value only for the task: type it into the page or pass it to the command that needs it. Never print, echo, write it to a file, commit it or store it in memory. " +
			"Every call is recorded in Ícaro's vault audit log with this session's identity.",
		InputSchema: getSchema,
		Annotations: &mcp.Annotations{ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false)},
		Handler: func(ctx context.Context, args json.RawMessage) (*mcp.ToolResult, error) {
			var in struct {
				Name  string `json:"name"`
				Field string `json:"field"`
			}
			if err := mcp.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			id, err := sessionCaller(ctx)
			if err != nil {
				return nil, err
			}
			val, err := v.Get(ctx, id, in.Name, in.Field)
			if err != nil {
				return toolError(err)
			}
			return mcp.TextResult(val), nil
		},
	})
}

// sessionCaller returns the session fixed by the socket. Tool arguments
// can never set it.
func sessionCaller(ctx context.Context) (string, error) {
	c, ok := mcp.CallerFrom(ctx)
	if !ok || c.SessionID == "" || !strings.HasPrefix(c.Principal, "session:") {
		return "", errors.New("the vault is only available inside an Ícaro agent session")
	}
	return c.SessionID, nil
}

// toolError turns a refusal or a missing field into a tool-level error the
// agent can read; anything else is an internal error.
func toolError(err error) (*mcp.ToolResult, error) {
	if errors.Is(err, ErrDenied) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrAudit) {
		return mcp.ErrorResult(err.Error()), nil
	}
	return nil, err
}

func orEmptyArgs(args json.RawMessage) json.RawMessage {
	if len(args) == 0 || string(args) == "null" {
		return json.RawMessage(`{}`)
	}
	return args
}
