package api

import (
	"net/http"
	"strconv"

	"icaro/internal/service"
	"icaro/internal/service/previewsvc"
)

type previewPathBody struct {
	Path  string `json:"path"`
	Force bool   `json:"force,omitempty"`
}

type previewAllowBody struct {
	Path     string   `json:"path"`
	Findings []string `json:"findings"`
	// Confirm must be true: allowing a finding weakens the compose lint.
	Confirm bool `json:"confirm"`
}

// RegisterPreviews mounts the preview routes.
func RegisterPreviews(s *Server, ps *previewsvc.Service) {
	h := &previewHandlers{s: s, ps: ps}
	mux := s.Mux()
	mux.Handle("GET /api/v1/previews", s.Auth(service.ScopeRead, h.list))
	mux.Handle("GET /api/v1/previews/{id}", s.Auth(service.ScopeRead, h.get))
	mux.Handle("GET /api/v1/previews/{id}/logs", s.Auth(service.ScopeRead, h.logs))
	mux.Handle("POST /api/v1/previews/up", s.Auth(service.ScopeWrite, h.up))
	mux.Handle("POST /api/v1/previews/down", s.Auth(service.ScopeWrite, h.down))
	mux.Handle("POST /api/v1/previews/remove", s.Auth(service.ScopeWrite, h.remove))
	mux.Handle("POST /api/v1/previews/lint", s.Auth(service.ScopeRead, h.lint))
	mux.Handle("POST /api/v1/previews/allow", s.Auth(service.ScopeAdmin, h.allow))
}

type previewHandlers struct {
	s  *Server
	ps *previewsvc.Service
}

// reply writes v, or the error.
func (h *previewHandlers) reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		h.s.WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (h *previewHandlers) list(w http.ResponseWriter, r *http.Request) {
	list, err := h.ps.List(r.Context())
	h.reply(w, map[string]any{"previews": list}, err)
}

func (h *previewHandlers) get(w http.ResponseWriter, r *http.Request) {
	p, err := h.ps.Get(r.Context(), r.PathValue("id"))
	h.reply(w, p, err)
}

func (h *previewHandlers) logs(w http.ResponseWriter, r *http.Request) {
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if _, err := h.ps.Get(r.Context(), r.PathValue("id")); err != nil {
		h.s.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err := h.ps.Logs(r.Context(), r.PathValue("id"), tail, w); err != nil {
		_, _ = w.Write([]byte("\n(logs unavailable: " + err.Error() + ")\n"))
	}
}

func (h *previewHandlers) readPath(w http.ResponseWriter, r *http.Request) (previewPathBody, bool) {
	var in previewPathBody
	if err := ReadJSON(r, &in); err != nil {
		h.s.WriteError(w, err)
		return in, false
	}
	return in, true
}

func (h *previewHandlers) up(w http.ResponseWriter, r *http.Request) {
	if in, ok := h.readPath(w, r); ok {
		p, err := h.ps.Up(r.Context(), in.Path, in.Force)
		h.reply(w, p, err)
	}
}

func (h *previewHandlers) down(w http.ResponseWriter, r *http.Request) {
	if in, ok := h.readPath(w, r); ok {
		p, err := h.ps.Down(r.Context(), in.Path)
		h.reply(w, p, err)
	}
}

func (h *previewHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if in, ok := h.readPath(w, r); ok {
		if err := h.ps.Remove(r.Context(), in.Path); err != nil {
			h.s.WriteError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *previewHandlers) lint(w http.ResponseWriter, r *http.Request) {
	if in, ok := h.readPath(w, r); ok {
		res, err := h.ps.Lint(r.Context(), in.Path)
		h.reply(w, res, err)
	}
}

func (h *previewHandlers) allow(w http.ResponseWriter, r *http.Request) {
	var in previewAllowBody
	if err := ReadJSON(r, &in); err != nil {
		h.s.WriteError(w, err)
		return
	}
	actor := "unknown"
	if t := TokenFrom(r.Context()); t != nil {
		actor = t.Name
	}
	res, err := h.ps.Allow(r.Context(), in.Path, in.Findings, in.Confirm, actor)
	h.reply(w, res, err)
}
