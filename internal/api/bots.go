package api

import (
	"net/http"

	"icaro/internal/service"
	"icaro/internal/service/botsvc"
)

// RegisterBots mounts the bot management endpoints (ADR 0051). Only
// people manage bots: these routes take an API token or the UI's session,
// never an agent's identity. Reading needs read scope; every change needs
// write.
func RegisterBots(s *Server, b *botsvc.Service) {
	h := &botHandlers{s: s, b: b}
	m := s.Mux()
	m.Handle("GET /api/v1/bots", s.Auth(service.ScopeRead, h.list))
	m.Handle("POST /api/v1/bots", s.Auth(service.ScopeWrite, h.create))
	m.Handle("GET /api/v1/bots/{name}", s.Auth(service.ScopeRead, h.get))
	m.Handle("PATCH /api/v1/bots/{name}", s.Auth(service.ScopeWrite, h.update))
	m.Handle("DELETE /api/v1/bots/{name}", s.Auth(service.ScopeWrite, h.remove))
	m.Handle("POST /api/v1/bots/{name}/{action}", s.Auth(service.ScopeWrite, h.move))
	m.Handle("POST /api/v1/bots/{name}/reset-login", s.Auth(service.ScopeWrite, h.resetLogin))
}

type botHandlers struct {
	s *Server
	b *botsvc.Service
}

func (h *botHandlers) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.List(r.Context(), r.URL.Query().Get("all") == "true")
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	if out == nil {
		out = []botsvc.Bot{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bots": out})
}

func (h *botHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in botsvc.CreateRequest
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	b, err := h.b.Create(r.Context(), actor(r), in)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (h *botHandlers) get(w http.ResponseWriter, r *http.Request) {
	b, err := h.b.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *botHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in botsvc.UpdateRequest
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	b, err := h.b.Update(r.Context(), r.PathValue("name"), in)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *botHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.b.Remove(r.Context(), r.PathValue("name")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *botHandlers) move(w http.ResponseWriter, r *http.Request) {
	b, err := h.b.Move(r.Context(), r.PathValue("name"), r.PathValue("action"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *botHandlers) resetLogin(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.ResetLogin(r.Context(), r.PathValue("name"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
