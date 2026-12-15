package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"icaro/internal/service"
	"icaro/internal/service/updatesvc"
)

// RegisterUpdate mounts the automatic-update routes (ADR 0060):
//
//	GET  /api/v1/update         the state, policy and install mode (read)
//	GET  /api/v1/update/events  SSE: event update, data Status, on change (read)
//	POST /api/v1/update/check   ask the release source now (admin)
//	POST /api/v1/update/skip    {"version": "v1.2.3"} stops offering it; "" clears (admin)
//	POST /api/v1/update/install install the newest release now; 202, the daemon restarts (admin)
func RegisterUpdate(s *Server, u *updatesvc.Service) {
	m := s.Mux()
	m.Handle("GET /api/v1/update", s.Auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		st, err := u.Status(r.Context())
		if err != nil {
			s.WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, st)
	}))
	m.Handle("POST /api/v1/update/check", s.Auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		st, err := u.Check(r.Context())
		if err != nil {
			s.WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, st)
	}))
	m.Handle("POST /api/v1/update/install", s.Auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		st, err := u.Install(r.Context())
		if err != nil {
			s.WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusAccepted, st)
	}))
	m.Handle("POST /api/v1/update/skip", s.Auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Version string `json:"version"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			s.WriteError(w, &service.BadRequest{Msg: "body must be {\"version\": \"v1.2.3\"}"})
			return
		}
		st, err := u.Skip(r.Context(), body.Version)
		if err != nil {
			s.WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, st)
	}))
	m.Handle("GET /api/v1/update/events", s.Auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		ch, err := u.Watch(r.Context())
		if err != nil {
			s.WriteError(w, err)
			return
		}
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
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
			case st, ok := <-ch:
				if !ok {
					return
				}
				b, err := json.Marshal(st)
				if err != nil {
					return
				}
				if _, err := fmt.Fprintf(w, "event: update\ndata: %s\n\n", b); err != nil || rc.Flush() != nil {
					return
				}
			}
		}
	}))
}
