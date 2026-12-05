package memory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"icaro/internal/logs"
	"icaro/internal/mcp"
)

// knownSecrets stands in for the daemon's secret store.
type knownSecrets struct {
	values []string
	err    error
}

func (k knownSecrets) Values(context.Context) ([]string, error) { return k.values, k.err }

const storedSecret = "pr0d-db-passw0rd" // a value in the secret store

// Regression: memory_write stored whatever an agent sent, so a token it
// read in a log or a .env value reached shared project memory and every
// session of the project, whatever its egress. Writes holding a known
// secret, a token-shaped string or a secret-named value are refused with
// an error that names the problem, never the value.
func TestWriteRefusesSecrets(t *testing.T) {
	engines(t, func(t *testing.T, e *Engine) {
		ctx := context.Background()
		e.SetSecrets(knownSecrets{values: []string{storedSecret, "abc"}})
		for _, tc := range []struct {
			name, where, what, value string
			req                      WriteRequest
		}{
			{"stored secret in body", "body line 2", "stored secret or vault entry", storedSecret,
				WriteRequest{Kind: KindFinding, Title: "DB login", Body: "connect with\npsql -W " + storedSecret}},
			{"stored secret in title", "title", "stored secret or vault entry", storedSecret,
				WriteRequest{Kind: KindDecision, Title: "password is " + storedSecret}},
			{"stored secret in source", "source", "stored secret or vault entry", storedSecret,
				WriteRequest{Kind: KindFinding, Title: "x", Source: "https://u:" + storedSecret + "@db.example"}},
			{"stored secret in metadata", `metadata key "conn.dsn"`, "stored secret or vault entry", storedSecret,
				WriteRequest{Kind: KindFinding, Title: "x", Metadata: map[string]any{"conn": map[string]any{"dsn": "postgres://app:" + storedSecret + "@db"}}}},
			{"GitHub token in a log excerpt", "body line 3", "a GitHub token", ghToken,
				WriteRequest{Kind: KindFinding, Title: "CI auth", Body: "the job log shows\n\n  remote: using " + ghToken}},
			{"Stripe key", "body line 1", "a Stripe secret or restricted key", stripeKey,
				WriteRequest{Kind: KindTask, Title: "rotate", Body: "rotate " + stripeKey}},
			{"bearer header", "body line 1", "an Authorization header value", "abcdefghijklmnop1234",
				WriteRequest{Kind: KindFinding, Title: "curl", Body: "-H 'Authorization: Bearer abcdefghijklmnop1234'"}},
			{"PEM key", "body line 2", "a PEM private key", "MIIEvQ",
				WriteRequest{Kind: KindFinding, Title: "key", Body: "found\n-----BEGIN PRIVATE KEY-----\nMIIEvQ\n-----END PRIVATE KEY-----"}},
			{"token in metadata array", `metadata key "seen"`, "a GitHub token", ghToken,
				WriteRequest{Kind: KindFinding, Title: "x", Metadata: map[string]any{"seen": []any{"ok", ghToken}}}},
			{".env assignment", "body line 2", "STRIPE_WEBHOOK_SECRET", "whsec0123456789",
				WriteRequest{Kind: KindFinding, Title: ".env holds", Body: "values:\nSTRIPE_WEBHOOK_SECRET=whsec0123456789"}},
			{"export with quotes", "body line 1", "DB_PASSWORD", "correct horse battery",
				WriteRequest{Kind: KindFinding, Title: "x", Body: `export DB_PASSWORD="correct horse battery"`}},
			{"YAML key", "body line 3", "password", "hunter2hunter2",
				WriteRequest{Kind: KindFinding, Title: "config", Body: "db:\n  user: app\n  password: hunter2hunter2  # prod"}},
			{"JSON key", "body line 2", "api_key", "plainvalue123",
				WriteRequest{Kind: KindFinding, Title: "config", Body: "{\n  \"api_key\": \"plainvalue123\",\n  \"region\": \"eu\"\n}"}},
			{"secret-named metadata", `metadata key "auth.api_key"`, "api_key", "plainvalue123",
				WriteRequest{Kind: KindFinding, Title: "x", Metadata: map[string]any{"auth": map[string]any{"api_key": "plainvalue123"}}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := e.Write(ctx, scopeA, tc.req)
				if !errors.Is(err, ErrSecret) || !errors.Is(err, ErrInvalid) {
					t.Fatalf("want a secret refusal (ErrSecret, ErrInvalid), got %v", err)
				}
				msg := err.Error()
				if strings.Contains(msg, tc.value) {
					t.Fatalf("the refusal quotes the secret: %s", msg)
				}
				if !strings.Contains(msg, tc.where) || !strings.Contains(msg, tc.what) {
					t.Fatalf("the refusal must name %q and %q: %s", tc.where, tc.what, msg)
				}
				var se *SecretError
				if !errors.As(err, &se) || se.Field == "" || se.What == "" {
					t.Fatalf("structured error: %#v", err)
				}
			})
		}
		// Nothing refused was stored.
		if res, _ := e.Query(ctx, scopeA, Query{Limit: 100}); len(res) != 0 {
			t.Fatalf("a refused write was stored: %v", titles(res))
		}

		// Prose, placeholders and references are not secrets.
		for i, req := range []WriteRequest{
			{Kind: KindDecision, Title: "Use the secret store", Body: "GH_TOKEN comes from `icaro secret set GH_TOKEN`."},
			{Kind: KindFinding, Title: "env", Body: "GH_TOKEN=$GH_TOKEN\nNPM_TOKEN=${{ secrets.NPM }}\nOPENAI_API_KEY=<your key>\nSTRIPE_SECRET_KEY=***\nAWS_SECRET_ACCESS_KEY=xxxxxxxxxxxx"},
			{Kind: KindFinding, Title: "prose", Body: "STRIPE_SECRET_KEY: set it in CI before deploy\nToken: rotated weekly by the platform team\npassword: required for the admin page"},
			{Kind: KindFinding, Title: "code", Body: "token := next()\nthe bearer token lives in the keychain\nbasic auth is off"},
			{Kind: KindFinding, Title: "short known value", Body: "abc is shorter than any value the redactor considers"},
			{Kind: KindTask, Title: "meta", Metadata: map[string]any{"token_count": 42, "tokens": "five words of prose here", "password": "", "secret": true}}, //nolint:gosec // secret-named keys without secrets: what this case checks
		} {
			if _, err := e.Write(ctx, scopeA, req); err != nil {
				t.Errorf("case %d refused: %v", i, err)
			}
		}

		// The secret store cannot be read: fail closed.
		boom := errors.New("secret store locked")
		e.SetSecrets(knownSecrets{err: boom})
		if _, err := e.Write(ctx, scopeA, WriteRequest{Kind: KindTask, Title: "anything"}); !errors.Is(err, boom) {
			t.Fatalf("a write that cannot be checked must fail: %v", err)
		}
		// Without a secret store, the patterns still apply.
		e.SetSecrets(nil)
		if _, err := e.Write(ctx, scopeA, WriteRequest{Kind: KindTask, Title: "push " + ghToken}); !errors.Is(err, ErrSecret) {
			t.Fatalf("token pattern without a secret store: %v", err)
		}
		if _, err := e.Write(ctx, scopeA, WriteRequest{Kind: KindTask, Title: "mention " + storedSecret}); err != nil {
			t.Fatalf("no store, no known values: %v", err)
		}
	})
}

// Regression: a secret used as a metadata key was not checked when its
// value was an empty object, and was quoted in the key path of a refusal
// found below it.
func TestWriteRefusesSecretMetadataKeys(t *testing.T) {
	e, _ := sqliteEngine(t)
	for i, meta := range []map[string]any{
		{ghToken: map[string]any{}},
		{ghToken: []any{}},
		{"seen": map[string]any{ghToken: 1}},
		{ghToken: map[string]any{"api_key": "plainvalue123"}},
	} {
		_, err := e.Write(context.Background(), scopeA, WriteRequest{Kind: KindFinding, Title: "x", Metadata: meta})
		if !errors.Is(err, ErrSecret) || strings.Contains(err.Error(), ghToken) || !strings.Contains(err.Error(), "a GitHub token") {
			t.Errorf("case %d: %v", i, err)
		}
	}
}

// The MCP tool returns the refusal to the agent as a tool error.
func TestMCPWriteRefusesSecret(t *testing.T) {
	e, _ := sqliteEngine(t)
	e.SetSecrets(knownSecrets{values: []string{storedSecret}})
	a := mcp.InProcess(e.NewMCPServer(""), mcp.Caller{ProjectID: "pa", SessionID: "s1", Scope: "write"})
	for _, args := range []map[string]any{
		{"kind": "finding", "title": "token", "body": "GH_TOKEN=" + ghToken},
		{"kind": "finding", "title": "db", "body": "password " + storedSecret},
	} {
		res := call(t, a, ToolWrite, args, nil)
		if !res.IsError || !strings.Contains(res.Content[0].Text, "refused") || strings.Contains(res.Content[0].Text, ghToken) || strings.Contains(res.Content[0].Text, storedSecret) {
			t.Fatalf("tool result: %+v", res)
		}
	}
}

// Put and Import are batch paths (the distiller runs in the background,
// an export holds many items), so they redact instead of refusing.
func TestPutAndImportRedactSecrets(t *testing.T) {
	engines(t, func(t *testing.T, e *Engine) {
		ctx := context.Background()
		e.SetSecrets(knownSecrets{values: []string{storedSecret}})
		items := []ImportItem{
			{Key: "a", Kind: KindFinding, Title: "login " + storedSecret, Body: "export GH_TOKEN=" + ghToken + "\npassword: hunter2hunter2",
				Source: "https://u:" + storedSecret + "@db", Metadata: map[string]any{"api_key": "plainvalue123", "n": 1, "list": []any{stripeKey}}},
			{Key: "b", Kind: KindFinding, Title: "clean", Body: "nothing to hide"},
		}
		rep, err := e.Put(ctx, scopeA, "distill:c1", items)
		if err != nil || rep.Imported != 2 {
			t.Fatal(rep, err)
		}
		// Idempotent on the redacted content.
		if rep, _ := e.Put(ctx, scopeA, "distill:c1", items); rep.Unchanged != 2 {
			t.Fatalf("re-put: %+v", rep)
		}
		got, err := e.ByOrigin(ctx, scopeA, "distill:c1", 10)
		if err != nil || len(got) != 2 {
			t.Fatal(got, err)
		}
		var all strings.Builder
		for _, m := range got {
			p, err := e.Provenance(ctx, scopeA, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			all.WriteString(p.Title + "\n" + p.Body + "\n" + p.Source + "\n")
			meta, _ := json.Marshal(p.Metadata)
			all.Write(append(meta, '\n'))
		}
		for _, leak := range []string{storedSecret, ghToken, "hunter2hunter2", "plainvalue123", stripeKey} {
			if strings.Contains(all.String(), leak) {
				t.Fatalf("%q stored:\n%s", leak, all.String())
			}
		}
		for _, kept := range []string{"export GH_TOKEN=" + logs.Redacted, "password: " + logs.Redacted, `"api_key":"` + logs.Redacted + `"`, "nothing to hide", `"n":1`} {
			if !strings.Contains(all.String(), kept) {
				t.Fatalf("%q missing:\n%s", kept, all.String())
			}
		}

		data := `[{"id":"m1","title":"deploy","content":"OPENAI_API_KEY=sk-abcdefghijklmnopqrstuvwxyz"}]`
		if _, err := e.Import(ctx, scopeA, "ai-memory", []byte(data)); err != nil {
			t.Fatal(err)
		}
		res, _ := e.Query(ctx, scopeA, Query{Text: "deploy"})
		if len(res) != 1 || strings.Contains(res[0].Body, "sk-abc") {
			t.Fatalf("import not redacted: %+v", res)
		}

		e.SetSecrets(knownSecrets{err: errors.New("locked")})
		if _, err := e.Put(ctx, scopeA, "distill:c2", items); err == nil {
			t.Fatal("put that cannot be checked must fail")
		}
	})
}

// A store that cannot list successors fails the query instead of
// returning unmarked results.
func TestIncludeSupersededSurfacesStoreFailure(t *testing.T) {
	ctx := context.Background()
	e, db := sqliteEngine(t)
	if _, err := e.Write(ctx, scopeA, WriteRequest{Kind: KindTask, Title: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `DROP TABLE memory_edges`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Query(ctx, scopeA, Query{IncludeSuperseded: true}); err == nil {
		t.Fatal("successor lookup failure must surface")
	}
}

func TestCredentialValueAndWalk(t *testing.T) {
	for v, want := range map[string]bool{
		"hunter2hunter2":             true,
		`"hunter2hunter2";`:          true,
		`'a quoted pass phrase' # x`: true,
		`'unterminated12`:            true,
		`"abc123def" and more`:       false, // prose after a quoted word
		"abc#defghi":                 true,  // a # inside the value is not a comment
		"abcdef...":                  false,
		"(generated)":                false,
		"short":                      false,
		"   ":                        false,
	} {
		if got := credentialValue(v); got != want {
			t.Errorf("credentialValue(%q) = %v, want %v", v, got, want)
		}
	}
	if got := keyName(`  export   GH_TOKEN = `); got != "GH_TOKEN" {
		t.Errorf("keyName = %q", got)
	}
	// walkMeta stops inside arrays too.
	var seen []string
	walkMeta(map[string]any{"a": []any{"1", "2", "3"}, "b": "4"}, "", "", func(_, _, val string) bool {
		seen = append(seen, val)
		return val != "2"
	})
	if strings.Join(seen, ",") != "1,2" {
		t.Fatalf("walk did not stop: %v", seen)
	}
}

// FuzzFindSecret: the write check slices untrusted agent text by match
// offsets; it must never panic, and a finding points inside the input.
func FuzzFindSecret(f *testing.F) {
	for _, s := range []string{
		"GH_TOKEN=" + ghToken, "export DB_PASSWORD=\"a b\"", "  password: 'x", "api_key: \"abcdefg\" , #", "é" + storedSecret,
		"TOKEN_X=ééééééé", "-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----", "key: \"\"\n", "A_SECRET=#",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		what, at := findSecret(s, []string{storedSecret})
		if (what == "") != (at == -1) || at >= len(s) || (what != "" && at < 0) {
			t.Fatalf("findSecret(%q) = %q at %d", s, what, at)
		}
		_ = credentialValue(s)
		_ = keyName(s)
	})
}
