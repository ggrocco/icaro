package usage

import (
	"context"
	"time"

	"icaro/internal/store"
)

// AssistantChats reports the token usage the workflow assistant's turns
// recorded from their CLI's event stream (ADR 0035). The chat's turns
// are the record: a Codex profile writes no transcript this package
// reads, and a Claude profile's lasts only as long as the chat's session
// layer, whose transcripts ClaudeCode therefore skips (RecordsOwnUsage).
// As for agent steps, only a profile that injects an API key carries the
// CLI's own cost figure, an estimate.
type AssistantChats struct {
	Store *store.Store
	// Inject lists the profiles that inject an API key.
	Inject map[string]bool
}

// Name implements Provider.
func (a *AssistantChats) Name() string { return "assistant" }

// Collect implements Provider: one record per chat and day, sourced as
// the chat, under the day each turn was sent.
func (a *AssistantChats) Collect(ctx context.Context, since time.Time, loc *time.Location) ([]Record, error) {
	rows, err := a.Store.ListChatUsage(ctx, since)
	if err != nil {
		return nil, err
	}
	type key struct{ chat, day string }
	agg := map[key]*Record{}
	cost := map[key]int64{}
	var order []key
	for _, r := range rows {
		k := key{r.ChatID, r.CreatedAt.In(loc).Format("2006-01-02")}
		rec := agg[k]
		if rec == nil {
			rec = &Record{Provider: a.Name(), Source: "chat " + r.ChatID, Day: k.day, Model: "profile " + r.Profile, Confidence: ConfidenceHigh}
			agg[k] = rec
			order = append(order, k)
		}
		rec.InputTokens += r.Input
		rec.OutputTokens += r.Output
		rec.CacheReadTokens += r.CacheRead
		rec.CacheWriteTokens += r.CacheWrite
		rec.Messages++
		if a.Inject[r.Profile] {
			cost[k] += r.CostMicro
		}
	}
	out := make([]Record, 0, len(order))
	for _, k := range order {
		rec := agg[k]
		if c := cost[k]; c > 0 {
			v := float64(c) / 1e6
			rec.CostUSD = &v
		}
		out = append(out, *rec)
	}
	return out, nil
}

// RecordsOwnUsage reports whether a session kind's usage is recorded in
// the database: an assistant chat's turns (chat_messages) and an agent
// step's attempts (step_runs). Their session layers' transcripts would
// count it twice. The kinds are session.KindAssist and session.KindStep;
// this package cannot import the session package (internal/desktop
// imports it and must stay free of the daemon's dependencies), so the
// test checks they match.
func RecordsOwnUsage(kind string) bool { return kind == "assist" || kind == "step" }

// recordedSessions returns ClaudeCode.SkipSession for a report with a
// store: a session whose row says its usage is recorded. A session the
// store cannot answer for is not skipped, so its transcripts still count.
func recordedSessions(ctx context.Context, st *store.Store) func(id string) bool {
	return func(id string) bool {
		row, err := st.GetSession(ctx, id)
		return err == nil && RecordsOwnUsage(row.Kind)
	}
}
