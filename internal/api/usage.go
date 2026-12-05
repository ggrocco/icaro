package api

import (
	"net/http"

	"icaro/internal/service"
	"icaro/internal/service/usagesvc"
)

// RegisterUsage mounts GET /api/v1/usage, the web UI's view of
// `icaro usage --json` (ADR 0022).
func RegisterUsage(s *Server, u *usagesvc.Service) {
	s.Mux().Handle("GET /api/v1/usage", s.Auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		rep, err := u.Report(r.Context(), r.URL.Query().Get("since"))
		if err != nil {
			s.WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, rep)
	}))
}
