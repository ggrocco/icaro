package inject

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// MCPPath is where the relay serves a session's MCP server (ADR 0047): a
// microVM session cannot reach a Unix socket across virtiofs, so its
// `icaro mcp` bridge posts here, through the egress proxy, with the
// session's capability token as a bearer token.
const MCPPath = "/mcp/"

// ErrNoMCP reports a session that has no MCP server on the relay.
var ErrNoMCP = errors.New("this session has no MCP server on the relay")

// MCPSessions returns the MCP handler of an authorized session, scoped to
// that session exactly as its Unix socket would be.
type MCPSessions interface {
	SessionMCP(ctx context.Context, sessionID string) (http.Handler, error)
}

func isMCP(path string) bool {
	return path == strings.TrimSuffix(MCPPath, "/") || strings.HasPrefix(path, MCPPath)
}

// serveMCP authorizes the token and hands the request to the session's
// MCP handler. The token is the only credential here and goes no further.
func (h *Handler) serveMCP(w http.ResponseWriter, r *http.Request) {
	if h.MCP == nil {
		writeError(w, http.StatusNotFound, "profile "+h.Profile+" serves no MCP on the relay")
		return
	}
	sid, err := h.Auth.Authorize(r.Context(), h.Profile, clientToken(r.Header))
	if err != nil {
		if errors.Is(err, ErrRefused) {
			// Nothing derived from the token is logged here: the refusal
			// says enough, and the session can be found from its profile.
			h.log().Warn("MCP relay refused: bad or stale session token", "profile", h.Profile)
			writeError(w, http.StatusUnauthorized, "this session's token is not valid (is the session running?)")
			return
		}
		h.log().Error("MCP relay: cannot check a session token", "profile", h.Profile)
		writeError(w, http.StatusServiceUnavailable, "cannot check the session token now")
		return
	}
	next, err := h.MCP.SessionMCP(r.Context(), sid)
	if err != nil {
		h.log().Warn("MCP relay: the session has no MCP server", "profile", h.Profile)
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	r.Header.Del("Authorization")
	r.Header.Del("X-Api-Key")
	next.ServeHTTP(w, r)
}
