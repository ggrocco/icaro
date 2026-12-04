package inject

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeMCP struct{}

func (fakeMCP) SessionMCP(_ context.Context, id string) (http.Handler, error) {
	if id != "SESSIONA" {
		return nil, ErrNoMCP
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The token never reaches the MCP server.
		//nolint:gosec // test echo of the request
		_, _ = io.WriteString(w, id+" "+r.URL.Path+" auth="+r.Header.Get("Authorization")+r.Header.Get("X-Api-Key"))
	}), nil
}

func TestMCPRelay(t *testing.T) {
	post := func(h *Handler, path, token string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	s := &Server{Profiles: map[string]map[string]string{"claude": {}}, Auth: fakeAuth{}, MCP: fakeMCP{}}
	h := s.Handler("claude")
	for _, path := range []string{"/mcp", "/mcp/"} {
		if code, body := post(h, path, tokenA); code != 200 || body != "SESSIONA "+path+" auth=" {
			t.Fatalf("%s: %d %s", path, code, body)
		}
	}
	if code, body := post(h, "/mcp/", ""); code != http.StatusUnauthorized || !strings.Contains(body, "not valid") {
		t.Fatalf("no token: %d %s", code, body)
	}
	if code, _ := post(s.Handler("other"), "/mcp/", tokenB); code != http.StatusForbidden {
		t.Fatalf("no MCP for session B: %d", code)
	}
	if code, _ := post(&Handler{Profile: "claude", Auth: fakeAuth{}}, "/mcp/", tokenA); code != http.StatusNotFound {
		t.Fatalf("no MCP wired: %d", code)
	}
	failing := &Handler{Profile: "claude", Auth: fakeAuth{fail: errors.New("db down")}, MCP: fakeMCP{}}
	if code, _ := post(failing, "/mcp/", tokenA); code != http.StatusServiceUnavailable {
		t.Fatalf("authorize error: %d", code)
	}
	// /mcpx is a provider path, not the MCP route.
	if code, _ := post(h, "/mcpx/v1", tokenA); code != http.StatusNotFound {
		t.Fatalf("/mcpx: %d", code)
	}
}
