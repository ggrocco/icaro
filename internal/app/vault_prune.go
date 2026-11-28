package app

import (
	"context"
	"log/slog"
	"time"

	"icaro/internal/vault"
)

// vaultPruner applies vault.audit_retention once at start and then every
// vaultPruneEvery. With no retention it returns at once.
type vaultPruner struct {
	v         *vault.Service
	retention time.Duration
	log       *slog.Logger
}

func (p *vaultPruner) Name() string { return "vault-audit-retention" }

func (p *vaultPruner) Run(ctx context.Context) error {
	if p.retention <= 0 {
		return nil
	}
	for {
		if n, err := p.v.Prune(ctx, p.retention); err != nil {
			p.log.Warn("vault audit retention failed", "err", err)
		} else if n > 0 {
			p.log.Info("vault audit pruned", "rows", n, "older_than", p.retention)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(vaultPruneEvery):
		}
	}
}
