package integrationsvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/service"
	"icaro/internal/store"
	"icaro/internal/workflow"
)

type stubSchedules struct {
	states []*store.CronState
	err    error
}

func (s stubSchedules) Next(context.Context) ([]*store.CronState, error) { return s.states, s.err }

// webhookSpec is a spec source with one webhook-triggered workflow.
type webhookSpec struct{}

func (webhookSpec) ActiveSpecs(context.Context) ([]*workflow.Spec, error) {
	return []*workflow.Spec{{Version: 1, Name: "deploy", Triggers: []workflow.TriggerSpec{{Integration: "webhook"}}}}, nil
}

func newHub(t *testing.T, dir string) (*integration.Hub, *secrets.Store, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	sec := secrets.New(st, key)
	hub := integration.NewHub(integration.HubOptions{Dir: dir, Store: st, Secrets: sec, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	hub.SetSpecSource(webhookSpec{})
	return hub, sec, st
}

func TestIntegrations(t *testing.T) {
	ctx := context.Background()
	hub, sec, _ := newHub(t, t.TempDir())
	fired := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := New(Options{Hub: hub, Credentials: sec, PublicURL: "https://icaro.example.com/", Schedules: stubSchedules{states: []*store.CronState{
		{Workflow: "nightly", Expr: "0 3 * * *", NextAt: fired, LastFiredAt: &fired},
		{Workflow: "hourly", Idx: 1, Expr: "0 * * * *", NextAt: fired},
	}}})
	if len(ManifestSchemaJSON()) == 0 || len(s.Integrations()) == 0 {
		t.Fatal("schema and builtin integrations")
	}
	if st, err := s.Reload(ctx); err != nil || len(st.Packs) == 0 || len(s.Status(ctx).Packs) == 0 {
		t.Fatalf("reload: %+v %v", st, err)
	}
	if info, err := s.Integration("github"); err != nil || info.Name != "github" {
		t.Fatalf("integration: %+v %v", info, err)
	}
	if _, err := s.Integration("nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("unknown integration: %v", err)
	}

	// Manifests: an invalid edit is a validation error, a valid one commits.
	var ve *ValidationError
	if _, err := s.EditManifest(ctx, "acme", []byte("version: 1\nname: acme\nbogus: 1\n"), "me"); !errors.As(err, &ve) {
		t.Fatalf("invalid manifest: %v", err)
	}
	if e, err := s.EditManifest(ctx, "acme", []byte("version: 1\nname: acme\ndescription: x\n"), "me"); err != nil || !e.Changed || e.Pack != integration.PackLocal {
		t.Fatalf("edit: %+v %v", e, err)
	}
	var br *service.BadRequest
	if err := s.Push(ctx, integration.PackLocal); !errors.As(err, &br) {
		t.Fatalf("a pack without a remote cannot be pushed: %v", err)
	}
	if sch, err := s.ActionSchema("github.create-issue"); err != nil || sch["required"] == nil {
		t.Fatalf("action schema: %v %v", sch, err)
	}
	if _, err := s.ActionSchema("nope.nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("unknown action: %v", err)
	}

	// Credentials.
	if p, err := s.PlanCredential("github", "token"); err != nil || p.Hosts[0] != "api.github.com" {
		t.Fatalf("plan: %+v %v", p, err)
	}
	if _, err := s.PlanCredential("github", "tokn"); !errors.As(err, &br) {
		t.Fatalf("unknown credential: %v", err)
	}
	if _, err := s.AddCredential(ctx, "github", "token", "ghp_abcdefghijklmnopqrstuvwxyz012345", nil); err != nil {
		t.Fatal(err)
	}
	if cs, err := s.Credentials(ctx); err != nil || len(cs) == 0 {
		t.Fatalf("credentials: %+v %v", cs, err)
	}
	if err := s.DeleteCredential(ctx, "github.token"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCredential(ctx, "github.token"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("deleting twice: %v", err)
	}

	// Deliveries: a generic webhook is recorded.
	toks, err := s.WebhookTokens(ctx)
	if err != nil || len(toks) != 1 || toks[0]["url"] != "https://icaro.example.com/hooks/webhook/"+toks[0]["token"] {
		t.Fatalf("tokens: %+v %v", toks, err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, toks[0]["path"], strings.NewReader(`{"ref":"main"}`))
	req.SetPathValue("token", toks[0]["token"])
	s.ServeHookToken(rec, req)
	ds, err := s.Deliveries(ctx, "", "", 10)
	if err != nil || len(ds) != 1 {
		t.Fatalf("deliveries after a webhook (%d %s): %+v %v", rec.Code, rec.Body, ds, err)
	}
	if d, err := s.Delivery(ctx, ds[0].ID); err != nil || d.ID != ds[0].ID {
		t.Fatalf("delivery: %+v %v", d, err)
	}
	if _, err := s.Delivery(ctx, "nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("unknown delivery: %v", err)
	}
	if _, err := s.Redeliver(ctx, ds[0].ID); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/hooks/github", strings.NewReader("{}"))
	req.SetPathValue("integration", "github")
	s.ServeHook(rec, req)
	if rec.Code < 400 {
		t.Fatalf("an unsigned github hook: %d", rec.Code)
	}
	rot, err := s.RotateWebhookToken(ctx, "deploy")
	if err != nil || rot["token"] == toks[0]["token"] {
		t.Fatalf("rotate: %+v %v", rot, err)
	}
	if _, err := s.RotateWebhookToken(ctx, "nope"); err == nil {
		t.Fatal("rotating the token of an unknown workflow")
	}

	// Schedules.
	if !s.HasSchedules() || New(Options{Hub: hub}).HasSchedules() {
		t.Fatal("HasSchedules")
	}
	sc, err := s.Schedules(ctx)
	if err != nil || len(sc) != 2 || sc[0]["last_fired_at"] != "2026-01-02T03:04:05Z" || sc[1]["last_fired_at"] != nil {
		t.Fatalf("schedules: %+v %v", sc, err)
	}
	if _, err := New(Options{Hub: hub, Schedules: stubSchedules{err: errors.New("boom")}}).Schedules(ctx); err == nil {
		t.Fatal("a scheduler failure")
	}
}

// A broken local pack or store fails the calls that need them.
func TestStorageFailures(t *testing.T) {
	ctx := context.Background()
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hub, sec, st := newHub(t, blocked)
	s := New(Options{Hub: hub, Credentials: sec})
	if _, err := s.EditManifest(ctx, "acme", []byte("version: 1\nname: acme\n"), "me"); err == nil {
		t.Fatal("edit under a file")
	}
	_ = st.Close()
	if _, err := s.WebhookTokens(ctx); err == nil {
		t.Fatal("tokens on a closed store")
	}
}

func TestMapIntegrationErr(t *testing.T) {
	for _, err := range []error{integration.ErrNotFound, store.ErrNotFound, fmt.Errorf("x: %w", secrets.ErrNotFound)} {
		if !errors.Is(mapErr(err), service.ErrNotFound) {
			t.Fatalf("%v", err)
		}
	}
	// Only the caller's mistakes become 400s, with their message.
	for _, err := range []error{
		fmt.Errorf("plan: %w", integration.ErrInvalid),
		fmt.Errorf("%w: host %q must be a hostname or *.domain", secrets.ErrInvalid, "a/b"),
	} {
		var br *service.BadRequest
		if !errors.As(mapErr(err), &br) || br.Msg != err.Error() {
			t.Fatalf("%v is a bad request", err)
		}
	}
	// Everything else stays as is, so writeError makes it an opaque 500.
	for _, err := range []error{errors.New("boom"), context.Canceled} {
		if got := mapErr(err); got != err {
			t.Fatalf("%v mapped to %v", err, got)
		}
	}
	if got := orEmpty[int](nil); got == nil || len(got) != 0 {
		t.Fatal("orEmpty(nil)")
	}
}
