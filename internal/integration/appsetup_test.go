package integration

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"icaro/internal/config"
)

// The bundled github manifest gives an App manifest with the actions'
// permissions, metadata read, read access to what its events need, and
// its events by GitHub name, without the installation events.
func TestAppTargetFromTheBundledManifest(t *testing.T) {
	f := newHookFixture(t, nil, config.WebhooksConfig{})
	got, err := f.hub.AppTarget("github")
	if err != nil {
		t.Fatal(err)
	}
	if got.APIBase != "https://api.github.com" || got.Host != "api.github.com" || got.WebBase != "https://github.com" || got.Client == nil {
		t.Fatalf("%+v", got)
	}
	want := map[string]string{"checks": "write", "contents": "read", "issues": "write", "metadata": "read", "pull_requests": "write", "statuses": "write"}
	if !reflect.DeepEqual(got.Permissions, want) {
		t.Fatalf("permissions %v", got.Permissions)
	}
	if strings.Join(got.Events, ",") != "check_run,check_suite,issue_comment,issues,pull_request,pull_request_review,push" {
		t.Fatalf("events %v", got.Events)
	}
	if _, err := f.hub.AppTarget("gitlab"); err == nil || !strings.Contains(err.Error(), "no github-app auth") {
		t.Fatalf("gitlab: %v", err)
	}
	if _, err := f.hub.AppTarget("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

// A configured GitHub Enterprise Server base URL moves the API and the
// web host; a manifest without a usable base URL is refused.
func TestAppTargetBaseURL(t *testing.T) {
	m := &Manifest{Name: "gh", Hosts: []string{"api.github.com"}, Actions: map[string]Action{
		"a": {App: &ActionApp{Permissions: map[string]string{"contents": "write"}}},
		"b": {App: &ActionApp{Permissions: map[string]string{"contents": "read"}}},
		"c": {},
	}, Triggers: &Triggers{Events: map[string]Event{"push": {}, "installation.created": {}, "custom.thing": {}}}}
	got, err := appTarget(m, "https://ghe.corp.example/api/v3/")
	if err != nil || got.APIBase != "https://ghe.corp.example/api/v3" || got.Host != "ghe.corp.example" || got.WebBase != "https://ghe.corp.example" {
		t.Fatalf("%+v %v", got, err)
	}
	// Write wins over read in either order, and an event with no known
	// permission adds none.
	if got.Permissions["contents"] != "write" || len(got.Permissions) != 2 || strings.Join(got.Events, ",") != "custom,push" {
		t.Fatalf("%+v", got)
	}
	if got, err := appTarget(m, ""); err != nil || got.APIBase != "https://api.github.com" || got.WebBase != "https://github.com" {
		t.Fatalf("hosts default: %+v %v", got, err)
	}
	for _, base := range []string{"ftp://x", "https://", "::"} {
		if _, err := appTarget(m, base); err == nil {
			t.Fatalf("%q accepted", base)
		}
	}
	if _, err := appTarget(&Manifest{Name: "x"}, ""); err == nil {
		t.Fatal("no base accepted")
	}
}
