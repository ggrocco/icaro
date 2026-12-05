package secretsvc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"icaro/internal/crypto"
	"icaro/internal/secrets"
	"icaro/internal/service"
	"icaro/internal/store"
)

func TestSecrets(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.NewKey()
	s := New(secrets.New(db, key))

	if err := s.Set(ctx, "gh", "ghp_1", []string{"api.github.com"}); err != nil {
		t.Fatal(err)
	}
	var br *service.BadRequest
	if err := s.Set(ctx, "bad name", "x", nil); !errors.As(err, &br) {
		t.Fatalf("an invalid name is a bad request: %v", err)
	}
	if infos, err := s.List(ctx); err != nil || len(infos) != 1 || infos[0].Name != "gh" {
		t.Fatalf("list: %+v %v", infos, err)
	}
	if err := s.Delete(ctx, "gh"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "gh"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("deleting twice: %v", err)
	}
	_ = db.Close()
	if err := s.Delete(ctx, "gh"); err == nil || errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a store failure passes through: %v", err)
	}
}
