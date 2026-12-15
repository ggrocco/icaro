package app

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/crypto"
	"icaro/internal/doctor"
	"icaro/internal/store"
)

func TestGitHubAppChecksOffline(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "")

	// No database: the checks are registered, and skip.
	cs := GitHubAppChecks(ctx, cfg, nil, nil)
	if len(cs) != 2 || cs[0].Name != "github app" || cs[1].Name != "github app installations" {
		t.Fatal(cs)
	}
	if r := cs[0].Run(ctx); r.Severity != doctor.Skipped || !strings.Contains(r.Detail, "no database") {
		t.Fatal(r)
	}

	st, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// A master key that cannot be loaded skips them too.
	t.Setenv(crypto.MasterKeyEnv, "short")
	if r := GitHubAppChecks(ctx, cfg, st, nil)[1].Run(ctx); r.Severity != doctor.Skipped || !strings.Contains(r.Detail, "secret store") {
		t.Fatal(r)
	}

	// With the key, the bundled github integration has no App configured.
	t.Setenv(crypto.MasterKeyEnv, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	cs = GitHubAppChecks(ctx, cfg, st, nil)
	if r := cs[0].Run(ctx); r.Severity != doctor.OK || !strings.Contains(r.Detail, "no GitHub App configured") {
		t.Fatal(r)
	}
	if r := cs[1].Run(ctx); r.Severity != doctor.OK {
		t.Fatal(r)
	}
}
