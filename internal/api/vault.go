package api

import (
	"errors"
	"net/http"
	"time"

	"icaro/internal/service"
	"icaro/internal/store"
	"icaro/internal/vault"
)

// RegisterVault mounts the vault's admin endpoints (ADR 0043). No response
// carries a value: agents read values only through vault_get on their
// session's MCP server. Listing and the audit need read scope; writes and
// grants need admin. Every call except reading the audit is audited.
func RegisterVault(s *Server, v *vault.Service) {
	h := &vaultHandlers{s: s, v: v}
	m := s.Mux()
	m.Handle("GET /api/v1/vault", s.Auth(store.ScopeRead, h.list))
	m.Handle("GET /api/v1/vault/audit", s.Auth(store.ScopeRead, h.audit))
	m.Handle("PUT /api/v1/vault/{name}", s.Auth(store.ScopeAdmin, h.put))
	m.Handle("DELETE /api/v1/vault/{name}", s.Auth(store.ScopeAdmin, h.remove))
	m.Handle("PUT /api/v1/vault/{name}/grants", s.Auth(store.ScopeAdmin, h.grant(true)))
	m.Handle("DELETE /api/v1/vault/{name}/grants", s.Auth(store.ScopeAdmin, h.grant(false)))
}

type vaultHandlers struct {
	s *Server
	v *vault.Service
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

// vaultActor names the API caller on audit rows.
func vaultActor(r *http.Request) vault.Actor {
	a := actor(r)
	if a == "" {
		a = "unknown"
	}
	return vault.Actor{Principal: a}
}

func (h *vaultHandlers) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.v.List(r.Context(), vaultActor(r))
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
	err := h.v.Set(r.Context(), vaultActor(r), vault.Entry{Name: r.PathValue("name"), Kind: in.Kind, URL: in.URL, Fields: in.Fields})
	if err != nil {
		h.s.writeError(w, vaultErr(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *vaultHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.v.Delete(r.Context(), vaultActor(r), r.PathValue("name")); err != nil {
		h.s.writeError(w, vaultErr(err))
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
		op := h.v.Revoke
		if add {
			op = h.v.Grant
		}
		if err := op(r.Context(), vaultActor(r), r.PathValue("name"), in.Profile, in.Project); err != nil {
			h.s.writeError(w, vaultErr(err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *vaultHandlers) audit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := vault.AuditFilter{Entry: q.Get("entry"), SessionID: q.Get("session"), Action: q.Get("action"), Limit: queryInt(r, "limit", 100)}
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

func vaultErr(err error) error {
	switch {
	case errors.Is(err, vault.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	case errors.Is(err, vault.ErrNotFound):
		return service.ErrNotFound
	}
	return err
}
