// Package integrationsvc is the service layer of integrations (ADR 0007):
// manifests and packs, credentials, webhook deliveries and tokens, and
// cron schedules (ADR 0045).
package integrationsvc

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"icaro/internal/integration"
	"icaro/internal/secrets"
	"icaro/internal/service"
	"icaro/internal/store"
)

// The types the integration routes serve.
type (
	Info           = integration.IntegrationInfo
	Status         = integration.Status
	CredentialInfo = integration.CredentialInfo
	CredentialPlan = integration.CredentialPlan
	DeliveryInfo   = integration.DeliveryInfo
	Outcome        = integration.Outcome
	// ValidationError is a manifest that failed validation; its Issues
	// say where.
	ValidationError = integration.ValidationError
)

// Schedules lists persisted cron state (implemented by the scheduler).
type Schedules interface {
	Next(ctx context.Context) ([]*store.CronState, error)
}

// Options configure the service.
type Options struct {
	Hub *integration.Hub
	// Credentials stores integration credentials (the secret store).
	Credentials integration.CredentialSetter
	// Schedules may be nil: there are no schedule routes.
	Schedules Schedules
	// PublicURL, when set, makes webhook token views carry a full URL.
	PublicURL string
	// GitHubApps runs GitHub App setup and status (ADR 0041); nil when
	// the daemon has no secret store.
	GitHubApps GitHubApps
}

// Service serves the integrations.
type Service struct{ o Options }

// New returns the service.
func New(o Options) *Service { return &Service{o: o} }

// ServeHook receives a webhook for a named integration; it authenticates
// per manifest, never by API token.
func (s *Service) ServeHook(w http.ResponseWriter, r *http.Request) { s.o.Hub.ServeHook(w, r) }

// ServeHookToken receives a generic webhook by its secret token.
func (s *Service) ServeHookToken(w http.ResponseWriter, r *http.Request) {
	s.o.Hub.ServeHookToken(w, r)
}

// ManifestSchemaJSON is the JSON Schema of an integration manifest.
func ManifestSchemaJSON() []byte { return integration.SchemaJSON() }

// Integrations lists the loaded integrations; never nil.
func (s *Service) Integrations() []Info { return orEmpty(s.o.Hub.Integrations()) }

// Status reports the packs, load errors and missing secrets.
func (s *Service) Status(ctx context.Context) Status { return s.o.Hub.Status(ctx) }

// Reload reloads the packs and reports the new status.
func (s *Service) Reload(ctx context.Context) (Status, error) {
	if err := s.o.Hub.Registry().Reload(ctx); err != nil {
		return Status{}, err
	}
	return s.o.Hub.Status(ctx), nil
}

// Integration returns one integration.
func (s *Service) Integration(name string) (*Info, error) {
	return wrap(s.o.Hub.Integration(name))
}

// ManifestEdit is the result of an edit to the local pack.
type ManifestEdit struct {
	Pack    string `json:"pack"`
	Commit  string `json:"commit"`
	Changed bool   `json:"changed"`
}

// EditManifest validates a manifest and commits it to the local pack on
// behalf of actor. An invalid manifest is a *ValidationError.
func (s *Service) EditManifest(ctx context.Context, name string, src []byte, actor string) (*ManifestEdit, error) {
	commit, err := s.o.Hub.EditManifest(ctx, name, src, actor)
	if err != nil {
		return nil, err
	}
	return &ManifestEdit{Pack: integration.PackLocal, Commit: commit, Changed: commit != ""}, nil
}

// Push pushes a pack to its remote. It stays a manual action (ADR 0007):
// edits commit locally, and a person decides when the remote sees them.
func (s *Service) Push(ctx context.Context, pack string) error {
	if err := s.o.Hub.Packs().Push(ctx, pack); err != nil {
		return &service.BadRequest{Msg: err.Error()}
	}
	return nil
}

// ActionSchema is the JSON Schema of an action's inputs.
func (s *Service) ActionSchema(ref string) (map[string]any, error) {
	schema, ok := s.o.Hub.Registry().Snapshot().ActionInputSchema(ref)
	if !ok {
		return nil, service.ErrNotFound
	}
	return schema, nil
}

// Credentials lists the credentials the integrations declare; never nil.
func (s *Service) Credentials(ctx context.Context) ([]CredentialInfo, error) {
	out, err := s.o.Hub.Credentials(ctx, s.o.Credentials)
	return orEmpty(out), err
}

// PlanCredential returns the default binding for `<integration>.<name>`.
func (s *Service) PlanCredential(integration, name string) (CredentialPlan, error) {
	return wrap(s.o.Hub.PlanCredential(integration, name))
}

// AddCredential stores an integration credential.
func (s *Service) AddCredential(ctx context.Context, integration, name, value string, hosts []string) (CredentialPlan, error) {
	return wrap(s.o.Hub.AddCredential(ctx, s.o.Credentials, integration, name, value, hosts))
}

// DeleteCredential removes a credential.
func (s *Service) DeleteCredential(ctx context.Context, name string) error {
	return mapErr(s.o.Credentials.Delete(ctx, name))
}

// Deliveries lists webhook deliveries; never nil.
func (s *Service) Deliveries(ctx context.Context, integration, status string, limit int) ([]DeliveryInfo, error) {
	out, err := s.o.Hub.Deliveries(ctx, integration, status, limit)
	return orEmpty(out), err
}

// Delivery returns one delivery.
func (s *Service) Delivery(ctx context.Context, id string) (*DeliveryInfo, error) {
	return wrap(s.o.Hub.Delivery(ctx, id))
}

// Redeliver runs a stored delivery through the pipeline again.
func (s *Service) Redeliver(ctx context.Context, id string) (*Outcome, error) {
	return wrap(s.o.Hub.Redeliver(ctx, id))
}

const timeFormat = "2006-01-02T15:04:05Z"

func (s *Service) tokenView(t *store.WebhookToken) map[string]string {
	path := "/hooks/webhook/" + t.Token
	v := map[string]string{"workflow": t.Workflow, "token": t.Token, "path": path, "created_at": t.CreatedAt.UTC().Format(timeFormat)}
	if s.o.PublicURL != "" {
		v["url"] = strings.TrimRight(s.o.PublicURL, "/") + path
	}
	return v
}

// WebhookTokens lists the generic webhook tokens, creating the missing
// ones for workflows with a webhook trigger.
func (s *Service) WebhookTokens(ctx context.Context) ([]map[string]string, error) {
	toks, err := s.o.Hub.SyncWebhookTokens(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]string{}
	for _, t := range toks {
		out = append(out, s.tokenView(t))
	}
	return out, nil
}

// RotateWebhookToken replaces a workflow's webhook token.
func (s *Service) RotateWebhookToken(ctx context.Context, workflow string) (map[string]string, error) {
	t, err := s.o.Hub.RotateWebhookToken(ctx, workflow)
	if err != nil {
		return nil, mapErr(err)
	}
	return s.tokenView(t), nil
}

// HasSchedules reports whether the service lists schedules.
func (s *Service) HasSchedules() bool { return s.o.Schedules != nil }

// Schedules lists the cron triggers and when each fires next.
func (s *Service) Schedules(ctx context.Context) ([]map[string]any, error) {
	states, err := s.o.Schedules.Next(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, c := range states {
		v := map[string]any{"workflow": c.Workflow, "trigger": c.Idx, "cron": c.Expr, "next_at": c.NextAt.UTC().Format(timeFormat)}
		if c.LastFiredAt != nil {
			v["last_fired_at"] = c.LastFiredAt.UTC().Format(timeFormat)
		}
		out = append(out, v)
	}
	return out, nil
}

func wrap[T any](v T, err error) (T, error) { return v, mapErr(err) }

// mapErr maps integration errors to the service vocabulary; anything else
// (a store failure, ...) passes through.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, integration.ErrNotFound), errors.Is(err, store.ErrNotFound), errors.Is(err, secrets.ErrNotFound):
		return service.ErrNotFound
	case errors.Is(err, integration.ErrInvalid), errors.Is(err, secrets.ErrInvalid):
		return &service.BadRequest{Msg: err.Error()}
	}
	return err
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
