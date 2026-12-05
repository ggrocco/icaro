package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/crypto"
	"icaro/internal/doctor"
	"icaro/internal/mcp"
	"icaro/internal/memory"
	"icaro/internal/store"
	"icaro/internal/vault"
)

func newVault(t *testing.T) (*vault.Service, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	return vault.New(st, key), st
}

func TestVaultWiring(t *testing.T) {
	a := newTestApp(t, startFakeDocker(t, &fakeDocker{}), nil)
	ctx := context.Background()
	if err := a.Vault.Set(ctx, vault.Actor{Principal: "local"}, vault.Entry{Name: "gh", Kind: vault.KindLogin, Fields: map[string]string{"password": "vault-pass-123"}}); err != nil {
		t.Fatal(err)
	}
	// Vault values join the secret store's redaction set.
	vals, err := a.Secrets.Values(ctx)
	if err != nil || !strings.Contains(strings.Join(vals, ","), "vault-pass-123") {
		t.Fatalf("redaction set: %v %v", vals, err)
	}
	// So a vault value an agent read with vault_get cannot be written to
	// shared project memory.
	if _, err := a.Memory.Write(ctx, memory.Scope{ProjectID: "p"}, memory.WriteRequest{Kind: memory.KindFinding, Title: "gh login", Body: "password is vault-pass-123"}); !errors.Is(err, memory.ErrSecret) {
		t.Fatalf("vault value written to memory: %v", err)
	}
	// The session MCP server has the vault tools; the host /mcp does not.
	has := func(s *mcp.Server, name string) bool {
		tools, err := mcp.InProcess(s, mcp.Caller{}).ListTools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tl := range tools {
			if tl.Name == name {
				return true
			}
		}
		return false
	}
	if !has(a.Memory.SessionServer(), vault.ToolGet) || !has(a.Memory.SessionServer(), vault.ToolList) {
		t.Fatal("vault tools missing from the session MCP server")
	}
	if has(a.MCP, vault.ToolGet) {
		t.Fatal("vault_get must not be on the host /mcp")
	}
}

func TestVaultCheck(t *testing.T) {
	v, st := newVault(t)
	ctx := context.Background()
	check := VaultCheck(v)
	if r := check.Run(ctx); r.Severity != doctor.OK {
		t.Fatalf("empty vault: %+v", r)
	}
	if err := v.Set(ctx, vault.Actor{}, vault.Entry{Name: "gh", Kind: vault.KindToken, Fields: map[string]string{"token": "t-123456"}}); err != nil {
		t.Fatal(err)
	}
	if r := check.Run(ctx); r.Severity != doctor.Warning || !strings.Contains(r.Detail, "gh") {
		t.Fatalf("ungranted: %+v", r)
	}
	_ = st.Close()
	if r := check.Run(ctx); r.Severity != doctor.Error {
		t.Fatalf("closed store: %+v", r)
	}
}

func TestVaultPruner(t *testing.T) {
	v, st := newVault(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// No retention: returns at once.
	if err := (&vaultPruner{v: v, log: quiet}).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if (&vaultPruner{}).Name() == "" {
		t.Fatal("name")
	}

	old := time.Now().Add(-48 * time.Hour)
	if err := st.AppendVaultAudit(ctx, &store.VaultAuditRow{At: old, Action: "get", Outcome: "ok"}); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { vaultPruneEvery = d }(vaultPruneEvery)
	vaultPruneEvery = 5 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- (&vaultPruner{v: v, retention: 24 * time.Hour, log: quiet}).Run(ctx) }()
	deadline := time.After(5 * time.Second)
	for {
		rows, _ := st.ListVaultAudit(ctx, store.VaultAuditFilter{})
		if len(rows) == 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("not pruned")
		case <-time.After(5 * time.Millisecond):
		}
	}
	// A failing prune is logged, not fatal; cancelling stops the loop.
	_ = st.Close()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestVaultChecksOffline(t *testing.T) {
	_, st := newVault(t)
	checks := VaultChecks(context.Background(), nil, st, nil)
	if len(checks) != 1 || checks[0].Run(context.Background()).Severity != doctor.OK {
		t.Fatalf("%+v", checks)
	}
}
