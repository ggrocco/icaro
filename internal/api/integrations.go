package api

import (
	"errors"
	"net/http"

	"icaro/internal/service"
	"icaro/internal/service/integrationsvc"
)

// IntegrationRoutes registers the Phase 3 routes: the unauthenticated,
// manifest-verified webhook endpoints and the authenticated integration,
// credential, delivery and schedule API.
func (s *Server) IntegrationRoutes(is *integrationsvc.Service) {
	m := s.mux
	// Inbound webhooks authenticate per manifest, never by API token.
	m.HandleFunc("POST /hooks/{integration}", is.ServeHook)
	m.HandleFunc("POST /hooks/webhook/{token}", is.ServeHookToken)
	s.githubAppRoutes(is)

	m.HandleFunc("GET /api/v1/schema/integration-manifest", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/schema+json")
		_, _ = w.Write(integrationsvc.ManifestSchemaJSON())
	})
	reply := func(w http.ResponseWriter, status int, v any, err error) {
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, status, v)
	}
	m.Handle("GET /api/v1/integrations", s.auth(service.ScopeRead, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"integrations": is.Integrations()})
	}))
	m.Handle("GET /api/v1/integrations/status", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, is.Status(r.Context()))
	}))
	m.Handle("POST /api/v1/integrations/reload", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		st, err := is.Reload(r.Context())
		reply(w, http.StatusOK, st, err)
	}))
	m.Handle("GET /api/v1/integrations/{name}", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		info, err := is.Integration(r.PathValue("name"))
		reply(w, http.StatusOK, info, err)
	}))
	m.Handle("PUT /api/v1/integrations/{name}/manifest", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		src, err := readYAML(r)
		if err != nil {
			s.writeError(w, err)
			return
		}
		out, err := is.EditManifest(r.Context(), r.PathValue("name"), []byte(src), "token:"+TokenFrom(r.Context()).Name)
		var ve *integrationsvc.ValidationError
		if errors.As(err, &ve) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "validation failed", "issues": ve.Issues})
			return
		}
		reply(w, http.StatusOK, out, err)
	}))
	m.Handle("POST /api/v1/packs/{pack}/push", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		err := is.Push(r.Context(), r.PathValue("pack"))
		reply(w, http.StatusOK, map[string]any{"pack": r.PathValue("pack"), "pushed": true}, err)
	}))
	m.Handle("GET /api/v1/actions/{ref}/schema", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		schema, err := is.ActionSchema(r.PathValue("ref"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/schema+json")
		writeJSON(w, http.StatusOK, schema)
	}))

	m.Handle("GET /api/v1/credentials", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		out, err := is.Credentials(r.Context())
		reply(w, http.StatusOK, map[string]any{"credentials": out}, err)
	}))
	m.Handle("GET /api/v1/credentials/plan", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		plan, err := is.PlanCredential(r.URL.Query().Get("integration"), r.URL.Query().Get("name"))
		reply(w, http.StatusOK, plan, err)
	}))
	m.Handle("POST /api/v1/credentials", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Integration string   `json:"integration"`
			Name        string   `json:"name"`
			Value       string   `json:"value"`
			Hosts       []string `json:"hosts"`
		}
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		plan, err := is.AddCredential(r.Context(), in.Integration, in.Name, in.Value, in.Hosts)
		reply(w, http.StatusCreated, plan, err)
	}))
	m.Handle("DELETE /api/v1/credentials/{name}", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		if err := is.DeleteCredential(r.Context(), r.PathValue("name")); err != nil {
			s.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	m.Handle("GET /api/v1/deliveries", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		out, err := is.Deliveries(r.Context(), q.Get("integration"), q.Get("status"), queryInt(r, "limit", 50))
		reply(w, http.StatusOK, map[string]any{"deliveries": out}, err)
	}))
	m.Handle("GET /api/v1/deliveries/{id}", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		d, err := is.Delivery(r.Context(), r.PathValue("id"))
		reply(w, http.StatusOK, d, err)
	}))
	m.Handle("POST /api/v1/deliveries/{id}/redeliver", s.auth(service.ScopeWrite, func(w http.ResponseWriter, r *http.Request) {
		out, err := is.Redeliver(r.Context(), r.PathValue("id"))
		reply(w, http.StatusAccepted, out, err)
	}))

	m.Handle("GET /api/v1/webhook-tokens", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		out, err := is.WebhookTokens(r.Context())
		reply(w, http.StatusOK, map[string]any{"tokens": out}, err)
	}))
	m.Handle("POST /api/v1/webhook-tokens/{workflow}/rotate", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		t, err := is.RotateWebhookToken(r.Context(), r.PathValue("workflow"))
		reply(w, http.StatusOK, t, err)
	}))

	if is.HasSchedules() {
		m.Handle("GET /api/v1/schedules", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
			out, err := is.Schedules(r.Context())
			reply(w, http.StatusOK, map[string]any{"schedules": out}, err)
		}))
	}
}
