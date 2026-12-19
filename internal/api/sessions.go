package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"icaro/internal/service"
	"icaro/internal/service/secretsvc"
	"icaro/internal/service/sessionsvc"
)

// RegisterSessions adds the session, project, profile and secret routes.
func (s *Server) RegisterSessions(ss *sessionsvc.Service, sec *secretsvc.Service) {
	m := s.mux
	m.Handle("GET /api/v1/projects", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		out, err := ss.Projects(r.Context())
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": out})
	}))
	m.Handle("GET /api/v1/sessions", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		out, err := ss.List(r.Context(), sessionsvc.ListFilter{Project: q.Get("project"), Kind: q.Get("kind"), Status: q.Get("status")})
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
	}))
	create := func(ensure bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var in sessionsvc.CreateRequest
			if err := readJSON(r, &in); err != nil {
				s.writeError(w, err)
				return
			}
			out, err := ss.Create(r.Context(), in, ensure)
			if err != nil {
				s.writeError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, out)
		}
	}
	m.Handle("POST /api/v1/sessions", s.auth(service.ScopeWrite, create(false)))
	m.Handle("POST /api/v1/sessions/ensure", s.auth(service.ScopeWrite, create(true)))
	m.Handle("GET /api/v1/sessions/{id}", s.auth(service.ScopeRead, s.byID(ss.Get)))
	m.Handle("GET /api/v1/sessions/{id}/exec", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		out, err := ss.Exec(r.Context(), r.PathValue("id"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}))
	// A terminal's lease (ADR 0060): held while the request is open. The
	// answer is an SSE stream: one "held" event, then keep-alives.
	m.Handle("POST /api/v1/sessions/{id}/terminal", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		release, err := ss.AcquireTerminal(r.Context(), r.PathValue("id"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		defer release()
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if _, err := fmt.Fprint(w, "event: held\ndata: {}\n\n"); err != nil || rc.Flush() != nil {
			return
		}
		keepAlive := time.NewTicker(sseKeepAlive)
		defer keepAlive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepAlive.C:
				if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil || rc.Flush() != nil {
					return
				}
			}
		}
	}))
	m.Handle("POST /api/v1/sessions/{id}/stop", s.auth(service.ScopeWrite, s.byID(ss.Stop)))
	m.Handle("POST /api/v1/sessions/{id}/start", s.auth(service.ScopeWrite, s.byID(ss.Start)))
	m.Handle("POST /api/v1/sessions/{id}/push", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		var in sessionsvc.PushRequest
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		out, err := ss.Push(r.Context(), r.PathValue("id"), in)
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.Handle("DELETE /api/v1/sessions/{id}", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		keep := r.URL.Query().Get("keep_worktree") == "true"
		if err := ss.Remove(r.Context(), r.PathValue("id"), keep); err != nil {
			s.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	m.Handle("GET /api/v1/profiles", s.auth(service.ScopeRead, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"profiles": ss.Profiles()})
	}))
	m.Handle("POST /api/v1/profiles/{name}/login", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		out, err := ss.BeginLogin(r.Context(), r.PathValue("name"), r.URL.Query().Get("force") == "true")
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}))
	// The login is over (done or failed): sessions of the profile may start.
	m.Handle("DELETE /api/v1/profiles/{name}/login", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		ss.EndLogin(r.PathValue("name"))
		w.WriteHeader(http.StatusNoContent)
	}))

	m.Handle("GET /api/v1/secrets", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		out, err := sec.List(r.Context())
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"secrets": out})
	}))
	m.Handle("PUT /api/v1/secrets/{name}", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Value string   `json:"value"`
			Hosts []string `json:"hosts"`
		}
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		if err := sec.Set(r.Context(), r.PathValue("name"), in.Value, in.Hosts); err != nil {
			s.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	m.Handle("DELETE /api/v1/secrets/{name}", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		if err := sec.Delete(r.Context(), r.PathValue("name")); err != nil {
			s.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

// byID serves a session action that takes the path's id.
func (s *Server) byID(f func(ctx context.Context, id string) (*sessionsvc.Session, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := f(r.Context(), r.PathValue("id"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}
