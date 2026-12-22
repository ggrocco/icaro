package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"icaro/internal/doctor"
	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/store"
)

// Auth modes of an integration with github-app auth.
const (
	ModeApp   = "app"
	ModeToken = "token"
	ModeNone  = "none"
)

// Installation is a recorded installation, as status shows it.
type Installation struct {
	ID                  int64  `json:"id"`
	Account             string `json:"account"`
	TargetType          string `json:"target_type,omitempty"`
	RepositorySelection string `json:"repository_selection,omitempty"`
	Suspended           bool   `json:"suspended"`
	Removed             bool   `json:"removed"`
}

// Status is the GitHub App side of an integration.
type Status struct {
	Integration string `json:"integration"`
	// Mode is the auth actions use: app, token or none.
	Mode string `json:"mode"`
	Host string `json:"host"`
	// AppID is the configured github.app_id, when it resolves.
	AppID string `json:"app_id,omitempty"`
	// App is the recorded App, when setup or a check recorded one.
	App            *AppInfo       `json:"app,omitempty"`
	Installations  []Installation `json:"installations"`
	LastTokenError *TokenError    `json:"last_token_error,omitempty"`
	// WebBase is where Apps are created on this server.
	WebBase string `json:"web_base"`
}

// credential resolves `<integ>.<name>` for host: "" when it is not
// stored, an error when it cannot be used there.
func (s *Setup) credential(ctx context.Context, integ, name, host string) (string, error) {
	if s.o.Secrets == nil {
		return "", errors.New("no secret store configured")
	}
	v, err := s.o.Secrets.ResolveFor(ctx, integ+"."+name, host)
	if errors.Is(err, secrets.ErrNotFound) {
		return "", nil
	}
	return v, err
}

// Status reports the integration's auth mode, App and installations.
func (s *Setup) Status(ctx context.Context, integ string) (*Status, error) {
	if integ == "" {
		integ = "github"
	}
	t, err := s.o.Target(integ)
	if err != nil {
		return nil, err
	}
	st := &Status{Integration: integ, Host: t.Host, Mode: ModeNone, WebBase: t.WebBase, Installations: []Installation{}}
	id, idErr := s.credential(ctx, integ, integration.CredAppID, t.Host)
	key, keyErr := s.credential(ctx, integ, integration.CredAppPrivateKey, t.Host)
	tok, tokErr := s.credential(ctx, integ, "token", t.Host)
	switch {
	case idErr == nil && keyErr == nil && id != "" && key != "":
		st.Mode, st.AppID = ModeApp, strings.TrimSpace(id)
	case tokErr == nil && tok != "":
		st.Mode = ModeToken
	}
	if s.o.Store != nil {
		a, err := s.o.Store.GetGitHubApp(ctx, t.Host)
		switch {
		case err == nil:
			st.App = &AppInfo{AppID: a.AppID, Slug: a.Slug, Owner: a.Owner, HTMLURL: a.HTMLURL, InstallURL: installURL(t, a.Slug)}
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
		ins, err := s.o.Store.ListGitHubInstallations(ctx)
		if err != nil {
			return nil, err
		}
		for _, in := range ins {
			st.Installations = append(st.Installations, Installation{
				ID: in.ID, Account: in.Account, TargetType: in.TargetType,
				RepositorySelection: in.RepositorySelection, Suspended: in.Suspended, Removed: in.Removed,
			})
		}
	}
	if s.o.Tokens != nil {
		if e, ok := s.o.Tokens.LastError(ctx, t.Host); ok {
			st.LastTokenError = &e
		}
	}
	return st, nil
}

// hookConfig is GET /app/hook/config.
type hookConfig struct {
	URL string `json:"url"`
}

// DoctorChecks are the GitHub App checks of an integration: its
// credentials, its key, GitHub's answer to a JWT, its webhook, and its
// installations.
func (s *Setup) DoctorChecks(integ string) []doctor.Check {
	return []doctor.Check{
		doctor.Func(CheckNames[0], func(ctx context.Context) doctor.Result { return s.checkApp(ctx, integ) }),
		doctor.Func(CheckNames[1], func(ctx context.Context) doctor.Result { return s.checkInstallations(ctx) }),
	}
}

// CheckNames are the names of DoctorChecks, in order.
var CheckNames = []string{"github app", "github app installations"}

func fail(sev doctor.Severity, format string, a ...any) doctor.Result {
	return doctor.Result{Severity: sev, Detail: fmt.Sprintf(format, a...)}
}

func (s *Setup) checkApp(ctx context.Context, integ string) doctor.Result {
	t, err := s.o.Target(integ)
	if err != nil {
		return fail(doctor.Error, "%v", err)
	}
	id, idErr := s.credential(ctx, integ, integration.CredAppID, t.Host)
	key, keyErr := s.credential(ctx, integ, integration.CredAppPrivateKey, t.Host)
	switch {
	case idErr != nil:
		return fail(doctor.Error, "%s.%s cannot be used for %s: %v", integ, integration.CredAppID, t.Host, idErr)
	case keyErr != nil:
		return fail(doctor.Error, "%s.%s cannot be used for %s: %v", integ, integration.CredAppPrivateKey, t.Host, keyErr)
	case id == "" && key == "":
		return doctor.Result{Severity: doctor.OK, Detail: "no GitHub App configured; actions use " + integ + ".token (icaro integration github-app create sets one up)"}
	case id == "" || key == "":
		missing := integration.CredAppID
		if key == "" {
			missing = integration.CredAppPrivateKey
		}
		return fail(doctor.Error, "the GitHub App is half configured: %s.%s is missing; run: icaro credential add %s %s", integ, missing, integ, missing)
	}
	id = strings.TrimSpace(id)
	k, err := ParsePrivateKey(key)
	if err != nil {
		return fail(doctor.Error, "%s.%s: %v", integ, integration.CredAppPrivateKey, err)
	}
	jwt, err := SignJWT(id, k, s.o.Now())
	if err != nil {
		return fail(doctor.Error, "sign the App JWT: %v", err)
	}
	app, err := getApp(ctx, t, jwt)
	if err != nil {
		return fail(doctor.Error, "%v", err)
	}
	if strconv.FormatInt(app.ID, 10) != id {
		return fail(doctor.Error, "%s.%s is %s, but the key belongs to App %d", integ, integration.CredAppID, id, app.ID)
	}
	detail := fmt.Sprintf("App %s (id %s) accepts the key", app.Slug, id)
	if gaps := appGaps(t, app); gaps != "" {
		return fail(doctor.Warning, "%s, but %s; add them in the App's settings on GitHub, then accept them on each installation", detail, gaps)
	}
	if s.o.PublicURL == "" {
		return doctor.Result{Severity: doctor.OK, Detail: detail + "; no daemon.public_url, so its webhook is not checked"}
	}
	want := strings.TrimRight(s.o.PublicURL, "/") + "/hooks/" + integ
	status, raw, err := request(ctx, t, http.MethodGet, "/app/hook/config", jwt)
	if err != nil {
		return fail(doctor.Warning, "%s; read its webhook: %v", detail, err)
	}
	var hc hookConfig
	if status != http.StatusOK || json.Unmarshal(raw, &hc) != nil {
		return fail(doctor.Warning, "%s; read its webhook: HTTP %d: %s", detail, status, snippet(raw))
	}
	if hc.URL != want {
		return fail(doctor.Warning, "%s, but its webhook goes to %q, not %s; set the App's webhook URL and make it active on GitHub", detail, hc.URL, want)
	}
	return doctor.Result{Severity: doctor.OK, Detail: detail + "; its webhook goes to " + want}
}

func (s *Setup) checkInstallations(ctx context.Context) doctor.Result {
	if s.o.Store == nil {
		return doctor.Result{Severity: doctor.OK, Detail: "no store"}
	}
	ins, err := s.o.Store.ListGitHubInstallations(ctx)
	if err != nil {
		return fail(doctor.Error, "%v", err)
	}
	var live int
	var suspended []string
	for _, in := range ins {
		if in.Removed {
			continue
		}
		live++
		if in.Suspended {
			suspended = append(suspended, fmt.Sprintf("%s (%d)", in.Account, in.ID))
		}
	}
	if len(suspended) > 0 {
		return fail(doctor.Warning, "suspended installation(s): %s; actions on their repositories fail until they are unsuspended on GitHub", strings.Join(suspended, ", "))
	}
	return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf("%d installation(s) recorded, none suspended", live)}
}

// appGaps names the permissions and events the bundled actions and
// triggers need that the App does not ask for: an App created before
// the manifest grew (ADR 0063 added issues and pull-request writes).
func appGaps(t integration.AppTarget, app *appResponse) string {
	var perms []string
	for name, want := range t.Permissions {
		got := app.Permissions[name]
		if got == "" || (want == "write" && got != "write" && got != "admin") {
			perms = append(perms, name+": "+want)
		}
	}
	var events []string
	for _, ev := range t.Events {
		if !slices.Contains(app.Events, ev) {
			events = append(events, ev)
		}
	}
	sort.Strings(perms)
	var parts []string
	if len(perms) > 0 {
		parts = append(parts, "it lacks the permissions "+strings.Join(perms, ", "))
	}
	if len(events) > 0 {
		parts = append(parts, "it does not subscribe to the events "+strings.Join(events, ", "))
	}
	return strings.Join(parts, " and ")
}
