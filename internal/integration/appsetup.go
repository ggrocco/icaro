package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"icaro/internal/config"
)

// AppTarget is what GitHub App setup needs from an integration whose
// manifest uses github-app auth (ADR 0041): where its API is, a guarded
// client for it, and the defaults of an App made for it.
type AppTarget struct {
	// APIBase is the REST API base URL (https://api.github.com, or a
	// GitHub Enterprise Server's https://<host>/api/v3).
	APIBase string
	// Host is APIBase's host: the App's credentials are bound to it.
	Host string
	// WebBase is the web UI on that server, where Apps are created and
	// installed (https://github.com, or https://<host>).
	WebBase string
	// Permissions are the App manifest's default permissions: the union
	// of the actions' app permissions, metadata read, and read access to
	// what the subscribed events need.
	Permissions map[string]string
	// Events are the App manifest's default events: the manifest's
	// events, by GitHub event name, without the installation events
	// GitHub sends every App anyway.
	Events []string
	// Client is the executor's guarded client for the integration (SSRF
	// guard, no redirects).
	Client *http.Client
}

// eventPermission is the repository permission GitHub requires before an
// App can subscribe to an event.
var eventPermission = map[string]string{
	"check_run": "checks", "check_suite": "checks", "commit_comment": "contents", "create": "contents",
	"delete": "contents", "deployment": "deployments", "deployment_status": "deployments",
	"issue_comment": "issues", "issues": "issues", "label": "metadata", "pull_request": "pull_requests",
	"pull_request_review": "pull_requests", "pull_request_review_comment": "pull_requests",
	"push": "contents", "release": "contents", "status": "statuses", "workflow_run": "actions",
}

// alwaysSent are the events every App receives without subscribing; an
// App manifest must not list them.
var alwaysSent = map[string]bool{"installation": true, "installation_repositories": true, "github_app_authorization": true}

// AppTarget returns the GitHub App setup target of a loaded integration
// whose manifest uses github-app auth.
func (h *Hub) AppTarget(name string) (AppTarget, error) {
	l, ok := h.registry.Snapshot().Get(name)
	if !ok {
		return AppTarget{}, fmt.Errorf("%w: integration %q", ErrNotFound, name)
	}
	m := l.Manifest
	if !usesApp(m) {
		return AppTarget{}, invalid("integration %q has no github-app auth", name)
	}
	var settings config.IntegrationConfig
	if h.executor.Settings != nil {
		settings = h.executor.Settings(name)
	}
	t, err := appTarget(m, settings.BaseURL)
	if err != nil {
		return AppTarget{}, err
	}
	t.Client = h.executor.client(settings.AllowPrivate)
	return t, nil
}

// appTarget computes a target from the manifest and the configured base
// URL (empty for the manifest's default).
func appTarget(m *Manifest, baseURL string) (AppTarget, error) {
	base := strings.TrimRight(baseURL, "/")
	if base == "" {
		base = strings.TrimRight(m.Config["base_url"].Default, "/")
	}
	if base == "" && len(m.Hosts) > 0 {
		base = "https://" + m.Hosts[0]
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return AppTarget{}, invalid("integration %q has no usable API base URL (%q)", m.Name, base)
	}
	host := strings.ToLower(u.Hostname())
	web := u.Scheme + "://" + u.Host
	if host == "api.github.com" {
		web = "https://github.com"
	}
	t := AppTarget{APIBase: base, Host: host, WebBase: web, Permissions: map[string]string{"metadata": "read"}}
	grant := func(perm, level string) {
		if t.Permissions[perm] != "write" {
			t.Permissions[perm] = level
		}
	}
	for _, a := range m.Actions {
		if a.App == nil {
			continue
		}
		for p, lvl := range a.App.Permissions {
			grant(p, lvl)
		}
	}
	seen := map[string]bool{}
	if m.Triggers != nil {
		for key := range m.Triggers.Events {
			ev, _, _ := strings.Cut(key, ".")
			if alwaysSent[ev] || seen[ev] {
				continue
			}
			seen[ev] = true
			t.Events = append(t.Events, ev)
			if p := eventPermission[ev]; p != "" {
				grant(p, "read")
			}
		}
	}
	sort.Strings(t.Events)
	return t, nil
}
