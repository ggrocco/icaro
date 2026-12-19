package api

import (
	"errors"
	"html/template"
	"net/http"

	"icaro/internal/service"
	"icaro/internal/service/integrationsvc"
)

// githubAppRoutes registers GitHub App setup (ADR 0041). The API routes
// take an admin token. The two browser pages GitHub's App Manifest flow
// needs take none: the UI session cookie is SameSite=Strict, so it never
// rides GitHub's cross-site redirect. Their credential is the flow's
// one-time state, random and valid for ten minutes, which only the admin
// who started the flow was given.
func (s *Server) githubAppRoutes(is *integrationsvc.Service) {
	m := s.mux
	reply := func(w http.ResponseWriter, status int, v any, err error) {
		if err != nil {
			s.writeError(w, err)
			return
		}
		writeJSON(w, status, v)
	}
	m.Handle("GET /api/v1/integrations/{name}/github-app", s.auth(service.ScopeRead, func(w http.ResponseWriter, r *http.Request) {
		st, err := is.GitHubAppStatus(r.Context(), r.PathValue("name"))
		reply(w, http.StatusOK, st, err)
	}))
	m.Handle("POST /api/v1/integrations/{name}/github-app", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		var in integrationsvc.AppBegin
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		f, err := is.BeginGitHubApp(r.Context(), r.PathValue("name"), in)
		reply(w, http.StatusCreated, f, err)
	}))
	m.Handle("PUT /api/v1/integrations/{name}/github-app", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			AppID      string `json:"app_id"`
			PrivateKey string `json:"private_key"`
		}
		if err := readJSON(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		a, err := is.UseGitHubApp(r.Context(), r.PathValue("name"), in.AppID, in.PrivateKey)
		reply(w, http.StatusOK, a, err)
	}))
	m.Handle("GET /api/v1/github-app/flows/{id}", s.auth(service.ScopeAdmin, func(w http.ResponseWriter, r *http.Request) {
		f, err := is.GitHubAppFlow(r.Context(), r.PathValue("id"))
		reply(w, http.StatusOK, f, err)
	}))

	m.HandleFunc("GET /github-app/start", func(w http.ResponseWriter, r *http.Request) {
		form, err := is.GitHubAppStart(r.Context(), r.URL.Query().Get("state"))
		if err != nil {
			setupPage(w, http.StatusForbidden, setupView{Title: "Setup link not valid", Error: integrationsvc.ErrSetupState.Error()})
			return
		}
		setupPage(w, http.StatusOK, setupView{Title: "Create the GitHub App", Form: &form})
	})
	m.HandleFunc("GET /github-app/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f, err := is.CompleteGitHubApp(r.Context(), q.Get("state"), q.Get("code"))
		switch {
		case errors.Is(err, integrationsvc.ErrSetupState):
			setupPage(w, http.StatusForbidden, setupView{Title: "Setup link not valid", Error: err.Error()})
		case err != nil && f == nil:
			setupPage(w, http.StatusServiceUnavailable, setupView{Title: "GitHub App setup failed", Error: err.Error()})
		case err != nil:
			setupPage(w, http.StatusBadGateway, setupView{Title: "GitHub App setup failed", Error: f.Error})
		default:
			setupPage(w, http.StatusOK, setupView{Title: "GitHub App created", Flow: f})
		}
	})
}

type setupView struct {
	Title string
	Error string
	Form  *integrationsvc.AppStartForm
	Flow  *integrationsvc.AppFlow
}

// setupTmpl renders the setup pages. html/template escapes every value;
// the page runs no script, so the user submits the manifest themselves.
var setupTmpl = template.Must(template.New("setup").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Ícaro: {{.Title}}</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:40rem;margin:3rem auto;padding:0 1rem;color:#222}button,a.button{font:inherit;padding:.5rem 1rem;border-radius:.4rem;border:1px solid #b3541e;background:#c2410c;color:#fff;text-decoration:none;cursor:pointer}code{background:#f3eee8;padding:0 .25rem}.error{color:#a11}</style>
</head><body>
<h1>{{.Title}}</h1>
{{with .Error}}<p class="error">{{.}}</p>{{end}}
{{with .Form}}<p>GitHub will show you the App's name, permissions and webhook before you create it. Nothing is created until you confirm there.</p>
<form method="post" action="{{.Action}}"><input type="hidden" name="manifest" value="{{.Manifest}}"><button type="submit">Continue to GitHub</button></form>{{end}}
{{with .Flow}}{{with .App}}<p>App <code>{{.Slug}}</code> (id {{.AppID}}) is created, and its credentials are stored in the daemon.</p>
{{if .InstallURL}}<p>Now install it on the repositories Ícaro should reach:</p><p><a class="button" href="{{.InstallURL}}">Install the App</a></p>{{end}}{{end}}
{{if not .WebhookActive}}<p>Its webhook is inactive, since the daemon has no <code>daemon.public_url</code>: actions work, triggers do not.</p>{{end}}
<p>You can close this page; <code>icaro integration status github</code> shows the App.</p>{{end}}
</body></html>
`))

func setupPage(w http.ResponseWriter, status int, v setupView) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = setupTmpl.Execute(w, v)
}
