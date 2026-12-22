package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"icaro/internal/service"
	"icaro/internal/service/accountsvc"
)

// RegisterAccounts mounts user accounts and strong sign-in (ADR 0062). It
// is called only under auth.mode accounts; from then on the browser signs
// in as a user, and POST /api/v1/ui/login refuses tokens.
//
// The /api/v1/auth routes need no authentication: they are how a browser
// gets one. They still need the CSRF header, so a cross-site page cannot
// drive a ceremony, and every passkey ceremony checks the browser-reported
// origin. /api/v1/account is the signed-in user's own; /api/v1/users needs
// admin.
func RegisterAccounts(s *Server, as *accountsvc.Service) {
	s.accounts = as
	h := &accountHandlers{s: s, as: as}
	m := s.mux
	m.HandleFunc("POST /api/v1/auth/enroll/begin", h.csrf(h.enrollBegin))
	m.HandleFunc("POST /api/v1/auth/enroll/finish", h.csrf(h.enrollFinish))
	m.HandleFunc("POST /api/v1/auth/passkey/begin", h.csrf(h.passkeyBegin))
	m.HandleFunc("POST /api/v1/auth/passkey/finish", h.csrf(h.passkeyFinish))
	m.HandleFunc("POST /api/v1/auth/fallback", h.csrf(h.fallback))
	// OpenID providers (ADR 0063). start and callback are top-level
	// navigations, so they cannot carry the CSRF header: the state, the
	// nonce and a binding cookie set at start protect them instead.
	m.HandleFunc("GET /api/v1/auth/oidc/{provider}/start", h.oidcStart)
	m.HandleFunc("GET /api/v1/auth/oidc/{provider}/callback", h.oidcCallback)
	m.HandleFunc("POST /api/v1/auth/oidc/stepup/begin", h.csrf(h.stepUpBegin))
	m.HandleFunc("POST /api/v1/auth/oidc/stepup/finish", h.csrf(h.stepUpFinish))

	m.Handle("GET /api/v1/account", s.auth(service.ScopeRead, h.account))
	m.Handle("POST /api/v1/account/passkeys/begin", s.auth(service.ScopeRead, h.addPasskeyBegin))
	m.Handle("POST /api/v1/account/passkeys/finish", s.auth(service.ScopeRead, h.addPasskeyFinish))
	m.Handle("DELETE /api/v1/account/passkeys/{id}", s.auth(service.ScopeRead, h.removePasskey))
	m.Handle("POST /api/v1/account/totp/begin", s.auth(service.ScopeRead, h.totpBegin))
	m.Handle("POST /api/v1/account/totp/finish", s.auth(service.ScopeRead, h.totpFinish))
	m.Handle("POST /api/v1/account/recovery-codes", s.auth(service.ScopeRead, h.regenerate))

	m.Handle("GET /api/v1/users", s.auth(service.ScopeAdmin, h.list))
	m.Handle("POST /api/v1/users", s.auth(service.ScopeAdmin, h.create))
	m.Handle("GET /api/v1/users/{name}", s.auth(service.ScopeAdmin, h.get))
	m.Handle("PATCH /api/v1/users/{name}", s.auth(service.ScopeAdmin, h.update))
	m.Handle("DELETE /api/v1/users/{name}", s.auth(service.ScopeAdmin, h.remove))
	m.Handle("POST /api/v1/users/{name}/disable", s.auth(service.ScopeAdmin, h.disable))
	m.Handle("POST /api/v1/users/{name}/enable", s.auth(service.ScopeAdmin, h.enable))
	m.Handle("POST /api/v1/users/{name}/reset", s.auth(service.ScopeAdmin, h.reset))
	m.Handle("POST /api/v1/users/{name}/identities", s.auth(service.ScopeAdmin, h.link))
	m.Handle("DELETE /api/v1/users/{name}/identities/{provider}", s.auth(service.ScopeAdmin, h.unlink))
}

type accountHandlers struct {
	s  *Server
	as *accountsvc.Service
}

// csrf refuses a request without the CSRF header (ADR 0023).
func (h *accountHandlers) csrf(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(CSRFHeader) != "1" {
			h.s.writeError(w, service.ErrForbidden)
			return
		}
		next(w, r)
	}
}

// signedIn sets the session cookie and answers with the principal.
func (h *accountHandlers) signedIn(w http.ResponseWriter, r *http.Request, sess *accountsvc.Session, err error) {
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	setSessionCookie(w, r, sess.Cookie)
	writeJSON(w, http.StatusOK, map[string]any{
		"name": sess.Principal.Name, "scope": sess.Principal.Scope, "method": sess.Principal.Method,
		"recovery_codes": sess.RecoveryCodes,
	})
}

func (h *accountHandlers) enrollBegin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	v, err := h.as.EnrollBegin(r.Context(), in.Code)
	h.reply(w, v, err)
}

func (h *accountHandlers) enrollFinish(w http.ResponseWriter, r *http.Request) {
	var in accountsvc.EnrollFinish
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	sess, err := h.as.EnrollFinish(r.Context(), in)
	h.signedIn(w, r, sess, err)
}

func (h *accountHandlers) passkeyBegin(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.PasskeyBegin(r.Context())
	h.reply(w, v, err)
}

func (h *accountHandlers) passkeyFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Flow       string                        `json:"flow"`
		Credential *accountsvc.AssertionResponse `json:"credential"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	sess, err := h.as.PasskeyFinish(r.Context(), in.Flow, in.Credential)
	h.signedIn(w, r, sess, err)
}

func (h *accountHandlers) fallback(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		Code string `json:"code"`
		TOTP string `json:"totp"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	sess, err := h.as.Fallback(r.Context(), strings.TrimSpace(in.Name), in.Code, in.TOTP)
	h.signedIn(w, r, sess, err)
}

func cookieOf(r *http.Request) string {
	if c, err := r.Cookie(SessionCookie); err == nil {
		return c.Value
	}
	return ""
}

func (h *accountHandlers) reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *accountHandlers) account(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.Account(r.Context(), cookieOf(r))
	h.reply(w, v, err)
}

func (h *accountHandlers) addPasskeyBegin(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.AddPasskeyBegin(r.Context(), cookieOf(r))
	h.reply(w, v, err)
}

func (h *accountHandlers) addPasskeyFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Flow       string                           `json:"flow"`
		Name       string                           `json:"name"`
		Credential *accountsvc.RegistrationResponse `json:"credential"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	v, err := h.as.AddPasskeyFinish(r.Context(), cookieOf(r), in.Flow, in.Name, in.Credential)
	h.reply(w, v, err)
}

func (h *accountHandlers) removePasskey(w http.ResponseWriter, r *http.Request) {
	if err := h.as.RemovePasskey(r.Context(), cookieOf(r), r.PathValue("id")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *accountHandlers) totpBegin(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.TOTPBegin(r.Context(), cookieOf(r))
	h.reply(w, v, err)
}

func (h *accountHandlers) totpFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Flow string `json:"flow"`
		Code string `json:"code"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	if err := h.as.TOTPFinish(r.Context(), cookieOf(r), in.Flow, in.Code); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *accountHandlers) regenerate(w http.ResponseWriter, r *http.Request) {
	codes, err := h.as.RegenerateRecovery(r.Context(), cookieOf(r))
	h.reply(w, map[string]any{"recovery_codes": codes}, err)
}

func (h *accountHandlers) list(w http.ResponseWriter, r *http.Request) {
	us, err := h.as.List(r.Context())
	h.reply(w, map[string]any{"users": us}, err)
}

func (h *accountHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in accountsvc.NewUser
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	v, err := h.as.Create(r.Context(), in)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (h *accountHandlers) get(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.Get(r.Context(), r.PathValue("name"))
	h.reply(w, v, err)
}

func (h *accountHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in accountsvc.Update
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	v, err := h.as.Update(r.Context(), r.PathValue("name"), in)
	h.reply(w, v, err)
}

func (h *accountHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.as.Delete(r.Context(), r.PathValue("name")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *accountHandlers) disable(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.Disable(r.Context(), r.PathValue("name"))
	h.reply(w, v, err)
}

func (h *accountHandlers) enable(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.Enable(r.Context(), r.PathValue("name"))
	h.reply(w, v, err)
}

func (h *accountHandlers) reset(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.Reset(r.Context(), r.PathValue("name"))
	h.reply(w, v, err)
}

// setSessionCookie sets the browser session cookie (ADR 0023). Secure is
// set under TLS; the default UI listener is plain HTTP on loopback, where
// a Secure cookie is not portable.
func setSessionCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name: SessionCookie, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil, MaxAge: int(service.UISessionTTL / time.Second),
	})
}

// OIDCBindingCookie binds a sign-in at an OpenID provider to the browser
// that started it, so a callback URL replayed into another browser (login
// CSRF) is refused. SameSite=Lax: the callback is a top-level navigation
// from the provider's site, which a Strict cookie would not reach.
const OIDCBindingCookie = "icaro_oidc"

const oidcPath = "/api/v1/auth/oidc/"

func (h *accountHandlers) oidcStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	st, err := h.as.OIDCBegin(r.Context(), r.PathValue("provider"))
	if err != nil {
		var up *service.Upstream
		to := h.as.LinkURL("oidc/failed")
		if errors.As(err, &up) {
			to = h.as.LinkURL("oidc/unavailable")
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure under TLS only, as the session cookie
		Name: OIDCBindingCookie, Value: st.Binding, Path: oidcPath, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil, MaxAge: int(accountsvc.OIDCFlowTTL / time.Second),
	})
	http.Redirect(w, r, st.URL, http.StatusFound)
}

func (h *accountHandlers) oidcCallback(w http.ResponseWriter, r *http.Request) {
	// The URL carries the code: keep it out of the next page's Referer.
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	binding := ""
	if c, err := r.Cookie(OIDCBindingCookie); err == nil {
		binding = c.Value
	}
	to, sess := h.as.OIDCFinish(r.Context(), accountsvc.OIDCCallback{
		Provider: r.PathValue("provider"), State: q.Get("state"), Code: q.Get("code"), Error: q.Get("error"), Binding: binding,
	})
	http.SetCookie(w, &http.Cookie{Name: OIDCBindingCookie, Value: "", Path: oidcPath, HttpOnly: true, SameSite: http.SameSiteLaxMode, //nolint:gosec // as above
		Secure: r.TLS != nil, MaxAge: -1})
	if sess != nil {
		setSessionCookie(w, r, sess.Cookie)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (h *accountHandlers) stepUpBegin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	v, err := h.as.StepUpBegin(r.Context(), in.Token)
	h.reply(w, v, err)
}

func (h *accountHandlers) stepUpFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Flow       string                        `json:"flow"`
		Credential *accountsvc.AssertionResponse `json:"credential"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	sess, err := h.as.StepUpFinish(r.Context(), in.Flow, in.Credential)
	h.signedIn(w, r, sess, err)
}

func (h *accountHandlers) link(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider string `json:"provider"`
		Email    string `json:"email"`
	}
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	v, err := h.as.Link(r.Context(), r.PathValue("name"), in.Provider, in.Email)
	h.reply(w, v, err)
}

func (h *accountHandlers) unlink(w http.ResponseWriter, r *http.Request) {
	v, err := h.as.Unlink(r.Context(), r.PathValue("name"), r.PathValue("provider"))
	h.reply(w, v, err)
}
