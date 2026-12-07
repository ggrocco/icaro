package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSealedValues(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		if n, err := s.SealedValues(ctx); err != nil || n != 0 {
			t.Fatalf("empty database: %d %v", n, err)
		}
		if err := s.PutSecret(ctx, &SecretRow{Name: "a", ValueCT: []byte{1}}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutVaultEntry(ctx, &VaultEntryRow{Name: "v", Kind: "token", FieldsCT: []byte{1}}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutRemoteHost(ctx, &RemoteHostRow{Alias: "h", Label: "h", URL: "https://h.example", TokenCT: []byte{1}}); err != nil {
			t.Fatal(err)
		}
		if n, err := s.SealedValues(ctx); err != nil || n != 3 {
			t.Fatalf("one of each: %d %v", n, err)
		}
	})
}

func TestSealedValuesBeforeMigrating(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, SQLite, filepath.Join(t.TempDir(), "new.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if n, err := s.SealedValues(ctx); err != nil || n != 0 {
		t.Fatalf("unmigrated database: %d %v", n, err)
	}
	_ = s.Close()
	if _, err := s.SealedValues(ctx); err == nil {
		t.Fatal("a closed store must fail")
	}
}
