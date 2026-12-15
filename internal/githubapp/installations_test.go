package githubapp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"icaro/internal/integration"
	"icaro/internal/store"
)

type fakeInstallStore struct {
	rows []store.GitHubInstallation
	err  error
}

func (f *fakeInstallStore) PutGitHubInstallation(_ context.Context, in *store.GitHubInstallation) error {
	f.rows = append(f.rows, *in)
	return f.err
}

func TestInstallationsRecordsEvents(t *testing.T) {
	st := &fakeInstallStore{}
	r := &Installations{Store: st}
	payload := map[string]any{"installation_id": float64(7), "account": "acme", "target_type": "Organization", "repository_selection": "all", "suspended": true}
	r.ObserveEvents(context.Background(), "github", "d1", []integration.EventResult{
		{Event: "installation.created", Payload: payload},
		{Event: "installation.deleted", Payload: payload},
		{Event: "installation_repositories.added", Payload: map[string]any{"installation_id": float64(8)}},
		{Event: "push", Payload: payload},
		{Event: "installation.created", Error: "bad", Payload: payload},
		{Event: "installation.created", Payload: map[string]any{"installation_id": float64(0)}},
		{Event: "installation.created", Payload: map[string]any{"installation_id": "7"}},
	})
	want := []store.GitHubInstallation{
		{ID: 7, Account: "acme", TargetType: "Organization", RepositorySelection: "all", Suspended: true},
		{ID: 7, Account: "acme", TargetType: "Organization", RepositorySelection: "all", Suspended: true, Removed: true},
		{ID: 8},
	}
	if len(st.rows) != len(want) {
		t.Fatalf("%+v", st.rows)
	}
	for i := range want {
		if st.rows[i] != want[i] {
			t.Fatalf("%d: %+v", i, st.rows[i])
		}
	}
	// Other integrations, and no store, record nothing.
	r.ObserveEvents(context.Background(), "gitlab", "d1", []integration.EventResult{{Event: "installation.created", Payload: payload}})
	(&Installations{}).ObserveEvents(context.Background(), "github", "d1", []integration.EventResult{{Event: "installation.created", Payload: payload}})
	if len(st.rows) != 3 {
		t.Fatal(st.rows)
	}
	// A store error is logged, not raised.
	var buf bytes.Buffer
	st.err = errors.New("disk full")
	r.Log = slog.New(slog.NewTextHandler(&buf, nil))
	r.ObserveEvents(context.Background(), "github", "d1", []integration.EventResult{{Event: "installation.created", Payload: payload}})
	if !strings.Contains(buf.String(), "disk full") {
		t.Fatal(buf.String())
	}
	r.Log = nil
	r.ObserveEvents(context.Background(), "github", "d1", []integration.EventResult{{Event: "installation.created", Payload: payload}})
}
