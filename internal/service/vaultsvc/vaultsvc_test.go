package vaultsvc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"icaro/internal/crypto"
	"icaro/internal/service"
	"icaro/internal/store"
	"icaro/internal/vault"
)

func TestVault(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	s := New(vault.New(db, key))

	if err := s.Set(ctx, "", "gh", vault.KindLogin, "https://github.com", map[string]string{"username": "bot", "password": "p"}); err != nil {
		t.Fatal(err)
	}
	var br *service.BadRequest
	if err := s.Set(ctx, "tok", "bad name", vault.KindLogin, "", map[string]string{"password": "p"}); !errors.As(err, &br) {
		t.Fatalf("an invalid name is a bad request: %v", err)
	}
	if err := s.Grant(ctx, "tok", "gh", "browser", "", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Grant(ctx, "tok", "missing", "browser", "", true); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("grant on a missing entry: %v", err)
	}
	if err := s.Grant(ctx, "tok", "gh", "browser", "", false); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, "tok")
	if err != nil || len(list) != 1 || list[0].Name != "gh" {
		t.Fatalf("%+v %v", list, err)
	}
	if err := s.Delete(ctx, "tok", "gh"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "tok", "gh"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	rows, err := s.Audit(ctx, AuditFilter{Entry: "gh", Action: vault.ActionSet})
	if err != nil || len(rows) != 1 || rows[0].Principal != "unknown" {
		t.Fatalf("a caller with no name is audited as unknown: %+v %v", rows, err)
	}
	if mapErr(nil) != nil {
		t.Fatal("nil")
	}
}
