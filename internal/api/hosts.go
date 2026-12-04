package api

import (
	"net/http"

	"icaro/internal/service"
	"icaro/internal/service/hostsvc"
)

// RegisterHosts mounts the remote host routes (ADR 0034). Signing in and
// out stores and forgets other daemons' tokens, and makes this daemon call
// a URL of the caller's choosing, so both need admin.
func RegisterHosts(s *Server, hs *hostsvc.Service) {
	h := &hostHandlers{s: s, hs: hs}
	mux := s.Mux()
	mux.Handle("GET /api/v1/hosts", s.Auth(service.ScopeRead, h.list))
	mux.Handle("POST /api/v1/hosts", s.Auth(service.ScopeAdmin, h.login))
	mux.Handle("DELETE /api/v1/hosts/{alias}", s.Auth(service.ScopeAdmin, h.logout))
	mux.Handle("GET /api/v1/hosts/workflows", s.Auth(service.ScopeRead, h.workflows))
}

type hostHandlers struct {
	s  *Server
	hs *hostsvc.Service
}

func (h *hostHandlers) list(w http.ResponseWriter, r *http.Request) {
	hs, err := h.hs.List(r.Context())
	if err != nil {
		h.s.WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"hosts": hs})
}

func (h *hostHandlers) login(w http.ResponseWriter, r *http.Request) {
	var in hostsvc.Login
	if err := ReadJSON(r, &in); err != nil {
		h.s.WriteError(w, err)
		return
	}
	host, err := h.hs.Login(r.Context(), in)
	if err != nil {
		h.s.WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, host)
}

func (h *hostHandlers) logout(w http.ResponseWriter, r *http.Request) {
	if err := h.hs.Logout(r.Context(), r.PathValue("alias")); err != nil {
		h.s.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *hostHandlers) workflows(w http.ResponseWriter, r *http.Request) {
	out, err := h.hs.Workflows(r.Context(), r.URL.Query().Get("host"))
	if err != nil {
		h.s.WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}
