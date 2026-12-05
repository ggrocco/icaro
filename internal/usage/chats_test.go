package usage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"icaro/internal/session"
	"icaro/internal/store"
)

func usageStore(t *testing.T) *store.Store {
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
	return st
}

// transcript writes one Claude Code response into a session layer of a
// profile home, as the container's ~/.claude writes it.
func transcript(t *testing.T, home, layer, id string, at time.Time, input int64) {
	t.Helper()
	dir := filepath.Join(home, "sessions", id, layer, ".claude", "projects", "-work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"requestId":"req_%s","message":{"id":"msg_%s","model":"claude-sonnet-4-6","usage":{"input_tokens":%d,"output_tokens":1}}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), id, id, input)
	if err := os.WriteFile(filepath.Join(dir, "conv.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAssistantChatsInReport is the regression test for assistant usage
// missing from the report: chat_messages never entered BuildReport, so a
// Codex profile's chats were never counted, and a Claude profile's were
// counted only while the chat's transcript lasted. Chat turns are now
// reported from the database, and the transcripts in an assistant's (or
// an agent step's) session layer are not counted a second time; an
// interactive session's transcripts still are.
func TestAssistantChatsInReport(t *testing.T) {
	ctx := context.Background()
	st := usageStore(t)
	now := time.Now()
	homes := t.TempDir()
	home := filepath.Join(homes, "claude")

	sessions := map[string]*store.SessionRow{}
	for _, kind := range []string{session.KindAssist, session.KindStep, session.KindAgent} {
		row := &store.SessionRow{Kind: kind, Profile: "claude", Status: "running"}
		if err := st.CreateSession(ctx, row); err != nil {
			t.Fatal(err)
		}
		sessions[kind] = row
	}
	transcript(t, home, "upper", sessions[session.KindAssist].ID, now, 1000) // the chat's own turn
	transcript(t, home, "home", sessions[session.KindStep].ID, now, 500)     // a running step (copy-mode layer)
	transcript(t, home, "upper", sessions[session.KindAgent].ID, now, 7)     // an interactive session
	transcript(t, home, "upper", "01UNKNOWN", now, 3)                        // a layer without a row

	chat := &store.Chat{Profile: "claude", Agent: "claude", SessionID: sessions[session.KindAssist].ID}
	codex := &store.Chat{Profile: "api", Agent: "codex"}
	for c, u := range map[*store.Chat]store.ChatMessage{
		chat:  {InputTokens: 1000, OutputTokens: 1, CostMicro: 2000}, // a subscription login's figure
		codex: {InputTokens: 40, OutputTokens: 10, CacheRead: 5, CostMicro: 1500},
	} {
		if err := st.CreateChat(ctx, c); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			m := &store.ChatMessage{ChatID: c.ID, Role: store.RoleAssistant, Status: store.TurnQueued}
			if err := st.AddChatMessage(ctx, m); err != nil {
				t.Fatal(err)
			}
			m.Status, m.InputTokens, m.OutputTokens, m.CacheRead, m.CostMicro = store.TurnDone, u.InputTokens, u.OutputTokens, u.CacheRead, u.CostMicro
			if _, err := st.UpdateChatMessageIf(ctx, m, store.TurnQueued); err != nil {
				t.Fatal(err)
			}
		}
	}

	opts := ReportOptions{Roots: ProfileRoots(homes), Timezone: "UTC", Since: "1d", Now: now, Store: st, InjectProfiles: map[string]bool{"api": true}}
	r, err := BuildReport(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	cc := find(r.Records, "profile:claude", "claude-sonnet-4-6")
	if cc == nil || cc.InputTokens != 10 || cc.Messages != 2 {
		t.Fatalf("only the interactive and unknown layers are transcripts to count: %+v", cc)
	}
	sub := find(r.Records, "chat "+chat.ID, "profile claude")
	if sub == nil || sub.Provider != "assistant" || sub.InputTokens != 2000 || sub.OutputTokens != 2 || sub.Messages != 2 ||
		sub.CostUSD != nil || sub.Confidence != ConfidenceHigh || sub.Day != now.UTC().Format("2006-01-02") {
		t.Fatalf("subscription chat: %+v", sub)
	}
	api := find(r.Records, "chat "+codex.ID, "profile api")
	if api == nil || api.InputTokens != 80 || api.CacheReadTokens != 10 || api.CostUSD == nil || *api.CostUSD != 0.003 {
		t.Fatalf("inject chat: %+v", api)
	}
	var total int64
	for _, rec := range r.Records {
		total += rec.InputTokens
	}
	if total != 10+2000+80 {
		t.Fatalf("every token once: %d in %+v", total, r.Records)
	}

	// Without the database nothing else records those sessions, so their
	// transcripts are all the report has.
	opts.Store = nil
	r, err = BuildReport(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if cc := find(r.Records, "profile:claude", "claude-sonnet-4-6"); cc == nil || cc.InputTokens != 1510 || len(r.Records) != 1 {
		t.Fatalf("no store: %+v", r.Records)
	}

	// A store that cannot be read is an unavailable row, and the layers
	// are then counted rather than silently dropped.
	_ = st.Close()
	opts.Store = st
	r, _ = BuildReport(ctx, opts)
	if find(r.Records, "*", "") == nil {
		t.Fatalf("closed store: %+v", r.Records)
	}
	if cc := find(r.Records, "profile:claude", "claude-sonnet-4-6"); cc == nil || cc.InputTokens != 1510 {
		t.Fatalf("closed store, transcripts: %+v", r.Records)
	}
}

func TestRecordsOwnUsage(t *testing.T) {
	for kind, want := range map[string]bool{session.KindAssist: true, session.KindStep: true, session.KindAgent: false, session.KindRun: false} {
		if got := RecordsOwnUsage(kind); got != want {
			t.Errorf("%s: %v", kind, got)
		}
	}
}
