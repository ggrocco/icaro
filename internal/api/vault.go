package api

import (
	"net/http"
	"time"

	"icaro/internal/service"
	"icaro/internal/service/vaultsvc"
)

// RegisterVault mounts the vault's admin endpoints (ADR 0049). No response
// carries a value: agents read values only through vault_get on their
// session's MCP server. Listing and the audit need read scope; writes and
// grants need admin. Every call except reading the audit is audited.
func RegisterVault(s *Server, v *vaultsvc.Service) {
	h := &vaultHandlers{s: s, v: v}
	m := s.Mux()
	m.Handle("GET /api/v1/vault", s.Auth(service.ScopeRead, h.list))
	m.Handle("GET /api/v1/vault/audit", s.Auth(service.ScopeRead, h.audit))
	m.Handle("PUT /api/v1/vault/{name}", s.Auth(service.ScopeAdmin, h.put))
	m.Handle("DELETE /api/v1/vault/{name}", s.Auth(service.ScopeAdmin, h.remove))
	m.Handle("PUT /api/v1/vault/{name}/grants", s.Auth(service.ScopeAdmin, h.grant(true)))
	m.Handle("DELETE /api/v1/vault/{name}/grants", s.Auth(service.ScopeAdmin, h.grant(false)))
}

type vaultHandlers struct {
	s *Server
	v *vaultsvc.Service
}

// VaultEntryRequest is the body of PUT /api/v1/vault/{name}.
type VaultEntryRequest struct {
	Kind   string            `json:"kind"`
	URL    string            `json:"url,omitempty"`
	Fields map[string]string `json:"fields"`
}

// VaultGrantRequest is the body of the grant endpoints.
type VaultGrantRequest struct {
	Profile string `json:"profile"`
	Project string `json:"project,omitempty"`
}

func (h *vaultHandlers) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.v.List(r.Context(), actor(r))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out})
}

func (h *vaultHandlers) put(w http.ResponseWriter, r *http.Request) {
	var in VaultEntryRequest
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	if err := h.v.Set(r.Context(), actor(r), r.PathValue("name"), in.Kind, in.URL, in.Fields); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *vaultHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.v.Delete(r.Context(), actor(r), r.PathValue("name")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *vaultHandlers) grant(add bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in VaultGrantRequest
		if err := readJSON(r, &in); err != nil {
			h.s.writeError(w, err)
			return
		}
		if err := h.v.Grant(r.Context(), actor(r), r.PathValue("name"), in.Profile, in.Project, add); err != nil {
			h.s.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *vaultHandlers) audit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := vaultsvc.AuditFilter{Entry: q.Get("entry"), SessionID: q.Get("session"), Action: q.Get("action"), Limit: queryInt(r, "limit", 100)}
	if since := q.Get("since"); since != "" {
		t, err := time.Parse(time.RFC3339, since)
		if err != nil {
			h.s.writeError(w, &service.BadRequest{Msg: "since must be an RFC 3339 time"})
			return
		}
		f.Since = t
	}
	out, err := h.v.Audit(r.Context(), f)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": out})
}
