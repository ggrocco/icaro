package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestVaultEntriesAndGrants(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		defer func() { Now = time.Now }()
		Now = func() time.Time { return t0 }

		e := &VaultEntryRow{Name: "gh-login", Kind: "login", URL: "https://github.com", FieldsCT: []byte{1, 2}, FieldNames: []string{"password", "username"}, CreatedBy: "local"}
		if err := s.PutVaultEntry(ctx, e); err != nil {
			t.Fatal(err)
		}
		if err := s.PutVaultEntry(ctx, &VaultEntryRow{Name: "api", Kind: "token", FieldsCT: []byte{3}}); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetVaultEntry(ctx, "api")
		if err != nil || got.FieldNames == nil || len(got.FieldNames) != 0 || got.URL != "" {
			t.Fatalf("entry without fields: %+v %v", got, err)
		}

		if err := s.PutVaultGrant(ctx, &VaultGrantRow{Entry: "gh-login", Profile: "browser", CreatedBy: "local"}); err != nil {
			t.Fatal(err)
		}
		// Adding the same grant again is a no-op.
		if err := s.PutVaultGrant(ctx, &VaultGrantRow{Entry: "gh-login", Profile: "browser"}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutVaultGrant(ctx, &VaultGrantRow{Entry: "gh-login", Profile: "browser", Project: "/src/app"}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutVaultGrant(ctx, &VaultGrantRow{Entry: "missing", Profile: "browser"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("grant on a missing entry: %v", err)
		}

		// Replacing an entry keeps created_at, created_by and its grants.
		Now = func() time.Time { return t0.Add(time.Hour) }
		if err := s.PutVaultEntry(ctx, &VaultEntryRow{Name: "gh-login", Kind: "login", FieldsCT: []byte{9}, FieldNames: []string{"password"}, CreatedBy: "other"}); err != nil {
			t.Fatal(err)
		}
		got, err = s.GetVaultEntry(ctx, "gh-login")
		if err != nil {
			t.Fatal(err)
		}
		if string(got.FieldsCT) != "\x09" || len(got.FieldNames) != 1 || got.URL != "" || got.CreatedBy != "local" {
			t.Fatalf("replace: %+v", got)
		}
		if !got.CreatedAt.Equal(t0) || !got.UpdatedAt.Equal(t0.Add(time.Hour)) {
			t.Fatalf("timestamps: %v %v", got.CreatedAt, got.UpdatedAt)
		}
		grants, err := s.ListVaultGrants(ctx, "gh-login")
		if err != nil || len(grants) != 2 || grants[0].Project != "" || grants[1].Project != "/src/app" || grants[0].CreatedBy != "local" || !grants[0].CreatedAt.Equal(t0) {
			t.Fatalf("grants: %+v %v", grants, err)
		}
		all, err := s.ListVaultGrants(ctx, "")
		if err != nil || len(all) != 2 {
			t.Fatalf("all grants: %+v %v", all, err)
		}

		list, err := s.ListVaultEntries(ctx)
		if err != nil || len(list) != 2 || list[0].Name != "api" || list[1].Name != "gh-login" {
			t.Fatalf("list: %+v %v", list, err)
		}

		if err := s.DeleteVaultGrant(ctx, "gh-login", "browser", "/src/app"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteVaultGrant(ctx, "gh-login", "browser", "/src/app"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("revoke twice: %v", err)
		}

		// Deleting an entry takes its grants: a new entry of the same name
		// starts with none.
		if err := s.DeleteVaultEntry(ctx, "gh-login"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetVaultEntry(ctx, "gh-login"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted: %v", err)
		}
		if err := s.DeleteVaultEntry(ctx, "gh-login"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("delete twice: %v", err)
		}
		if err := s.PutVaultEntry(ctx, &VaultEntryRow{Name: "gh-login", Kind: "login", FieldsCT: []byte{1}}); err != nil {
			t.Fatal(err)
		}
		if g, err := s.ListVaultGrants(ctx, "gh-login"); err != nil || len(g) != 0 {
			t.Fatalf("grants inherited by a new entry: %+v %v", g, err)
		}
	})
}

func TestVaultAudit(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		defer func() { Now = time.Now }()
		for i := range 5 {
			Now = func() time.Time { return t0.Add(time.Duration(i) * time.Minute) }
			r := &VaultAuditRow{Action: "get", Entry: "gh", Field: "password", Principal: "session:s1", SessionID: "s1", Profile: "browser", Outcome: "ok"}
			if i%2 == 1 {
				r.Action, r.Outcome, r.Reason, r.SessionID, r.Entry = "denied", "denied", "no grant", "s2", fmt.Sprintf("e%d", i)
			}
			if err := s.AppendVaultAudit(ctx, r); err != nil {
				t.Fatal(err)
			}
			if r.ID == "" || r.At.IsZero() {
				t.Fatalf("id and time not filled in: %+v", r)
			}
		}
		// A caller-provided time is kept.
		if err := s.AppendVaultAudit(ctx, &VaultAuditRow{At: t0.Add(-time.Hour), Action: "set", Entry: "gh", Principal: "local", Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}

		rows, err := s.ListVaultAudit(ctx, VaultAuditFilter{})
		if err != nil || len(rows) != 6 {
			t.Fatalf("all: %d %v", len(rows), err)
		}
		if !rows[0].At.Equal(t0.Add(4*time.Minute)) || rows[5].Action != "set" {
			t.Fatalf("not newest first: %+v ... %+v", rows[0], rows[5])
		}
		if r := rows[1]; r.Action != "denied" || r.Reason != "no grant" || r.SessionID != "s2" || r.Profile != "browser" || r.Field != "password" || r.Principal != "session:s1" {
			t.Fatalf("fields: %+v", r)
		}

		cases := []struct {
			f    VaultAuditFilter
			want int
		}{
			{VaultAuditFilter{Entry: "gh"}, 4},
			{VaultAuditFilter{SessionID: "s2"}, 2},
			{VaultAuditFilter{Action: "denied"}, 2},
			{VaultAuditFilter{Since: t0.Add(2 * time.Minute)}, 3},
			{VaultAuditFilter{Entry: "gh", Action: "get", Since: t0.Add(time.Minute)}, 2},
			{VaultAuditFilter{Limit: 2}, 2},
			{VaultAuditFilter{Limit: 5000}, 6},
		}
		for _, c := range cases {
			got, err := s.ListVaultAudit(ctx, c.f)
			if err != nil || len(got) != c.want {
				t.Errorf("%+v: %d rows, want %d (%v)", c.f, len(got), c.want, err)
			}
		}

		n, err := s.PruneVaultAudit(ctx, t0.Add(time.Minute))
		if err != nil || n != 2 {
			t.Fatalf("prune: %d %v", n, err)
		}
		if rows, _ := s.ListVaultAudit(ctx, VaultAuditFilter{}); len(rows) != 4 {
			t.Fatalf("after prune: %d", len(rows))
		}
	})
}

// TestVaultClosedStore covers the query failures of every vault method.
func TestVaultClosedStore(t *testing.T) {
	s := sqliteStore(t)
	ctx := context.Background()
	_ = s.Close()
	if err := s.PutVaultEntry(ctx, &VaultEntryRow{Name: "a", Kind: "note", FieldsCT: []byte{1}}); err == nil {
		t.Error("put")
	}
	if _, err := s.GetVaultEntry(ctx, "a"); err == nil || errors.Is(err, ErrNotFound) {
		t.Error("get")
	}
	if _, err := s.ListVaultEntries(ctx); err == nil {
		t.Error("list")
	}
	if err := s.DeleteVaultEntry(ctx, "a"); err == nil {
		t.Error("delete")
	}
	if err := s.PutVaultGrant(ctx, &VaultGrantRow{Entry: "a", Profile: "p"}); err == nil {
		t.Error("grant")
	}
	if err := s.DeleteVaultGrant(ctx, "a", "p", ""); err == nil {
		t.Error("revoke")
	}
	if _, err := s.ListVaultGrants(ctx, "a"); err == nil {
		t.Error("grants")
	}
	if err := s.AppendVaultAudit(ctx, &VaultAuditRow{Action: "get", Outcome: "ok"}); err == nil {
		t.Error("append")
	}
	if _, err := s.ListVaultAudit(ctx, VaultAuditFilter{}); err == nil {
		t.Error("audit")
	}
	if _, err := s.PruneVaultAudit(ctx, time.Now()); err == nil {
		t.Error("prune")
	}
}

// TestVaultDeleteGrantsFirst: deleting an entry fails cleanly when its
// grants cannot be removed, and the entry stays.
func TestVaultDeleteGrantsFirst(t *testing.T) {
	s := sqliteStore(t)
	ctx := context.Background()
	if err := s.PutVaultEntry(ctx, &VaultEntryRow{Name: "a", Kind: "note", FieldsCT: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `DROP TABLE vault_grants`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteVaultEntry(ctx, "a"); err == nil {
		t.Fatal("delete without a grants table")
	}
	if _, err := s.GetVaultEntry(ctx, "a"); err != nil {
		t.Fatalf("entry lost: %v", err)
	}
}

func TestVaultEntriesTableGone(t *testing.T) {
	s := sqliteStore(t)
	ctx := context.Background()
	if _, err := s.DB().ExecContext(ctx, `DROP TABLE vault_entries`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteVaultEntry(ctx, "a"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("delete: %v", err)
	}
	if err := s.PutVaultGrant(ctx, &VaultGrantRow{Entry: "a", Profile: "p"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("grant: %v", err)
	}
}
