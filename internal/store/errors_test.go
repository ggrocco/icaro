package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestOpenErrors covers the connection failures a misconfigured
// database.url or a broken state directory produce.
func TestOpenErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := Open(ctx, SQLite, ""); err == nil {
		t.Fatal("empty sqlite path accepted")
	}
	if _, err := Open(ctx, "mysql", "x"); err == nil || !strings.Contains(err.Error(), "unsupported dialect") {
		t.Fatalf("unknown dialect: %v", err)
	}
	if _, err := Open(ctx, SQLite, filepath.Join(t.TempDir(), "missing", "t.db")); err == nil || !strings.Contains(err.Error(), "connect sqlite") {
		t.Fatalf("sqlite in a missing directory: %v", err)
	}
	// Nothing listens on port 1: the ping fails without a Postgres server.
	if _, err := Open(ctx, Postgres, "postgres://icaro@127.0.0.1:1/icaro?connect_timeout=2&sslmode=disable"); err == nil || !strings.Contains(err.Error(), "connect postgres") {
		t.Fatalf("unreachable postgres: %v", err)
	}
	if _, err := Open(ctx, Postgres, "postgres://%zz"); err == nil {
		t.Fatal("malformed postgres dsn accepted")
	}
}

func TestOpenSQLiteIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(context.Background(), SQLite, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if s.Dialect() != SQLite || s.DB() == nil {
		t.Fatal("accessors")
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("database file mode: %v %v", fi, err)
	}
}

func TestPendingMigrations(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	n, err := s.PendingMigrations(ctx)
	if err != nil || n == 0 {
		t.Fatalf("fresh database: %d pending, %v", n, err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PendingMigrations(ctx); err != nil || n != 0 {
		t.Fatalf("after migrate: %d pending, %v", n, err)
	}
}

// TestPostgresMigrations checks that a Postgres store reads the Postgres
// migrations without needing a server: only the embedded files are read.
func TestPostgresMigrations(t *testing.T) {
	ms, err := (&Store{dialect: Postgres}).migrations()
	if err != nil || len(ms) == 0 {
		t.Fatalf("%d migrations, %v", len(ms), err)
	}
	lite, err := (&Store{dialect: SQLite}).migrations()
	if err != nil || len(lite) != len(ms) {
		t.Fatalf("every migration exists for both dialects: %d sqlite, %d postgres, %v", len(lite), len(ms), err)
	}
	for i := range ms {
		if ms[i].version != lite[i].version {
			t.Fatalf("version %d vs %d", ms[i].version, lite[i].version)
		}
	}
	if _, err := (&Store{dialect: "nope"}).migrations(); err == nil {
		t.Fatal("a dialect without migrations must fail")
	}
}

func TestParseTSAcceptsRFC3339(t *testing.T) {
	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := parseTS("2026-01-02T03:04:05Z"); !got.Equal(want) {
		t.Fatalf("got %v", got)
	}
	if got := parseTS("garbage"); !got.IsZero() {
		t.Fatalf("garbage parsed as %v", got)
	}
}

// TestClosedDatabase drives every repository call against a closed pool:
// each must surface the driver error instead of a zero value or a panic.
func TestClosedDatabase(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, SQLite, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	f := MemoryFilter{ProjectID: "p"}
	calls := map[string]func() error{
		"Migrate": func() error { return s.Migrate(ctx) },
		"ClaimDueRun": func() error {
			_, err := s.ClaimDueRun(ctx, "daemon")
			return err
		},
		"ParkRun":   func() error { return s.ParkRun(ctx, "r", nil) },
		"CreateBot": func() error { return s.CreateBot(ctx, &BotRow{Name: "b", Profile: "claude"}) },
		"GetBot": func() error {
			_, err := s.GetBot(ctx, "b")
			return err
		},
		"ListBots": func() error {
			_, err := s.ListBots(ctx, true)
			return err
		},
		"UpdateBot":    func() error { return s.UpdateBot(ctx, &BotRow{ID: "b"}) },
		"SetBotStatus": func() error { return s.SetBotStatus(ctx, "b", BotPaused, BotActive) },
		"DeleteBot":    func() error { return s.DeleteBot(ctx, "b") },
		"ListBotThreads": func() error {
			_, err := s.ListBotThreads(ctx, "b", true)
			return err
		},
		"PostBotMessage": func() error {
			return s.PostBotMessage(ctx, BotPost{Thread: &BotThread{BotID: "b"}, Message: &BotMessage{}, Delivery: &BotDelivery{}})
		},
		"ListBotMessages": func() error {
			_, err := s.ListBotMessages(ctx, "t", 5)
			return err
		},
		"GetBotMessages": func() error {
			_, err := s.GetBotMessages(ctx, []string{"m"})
			return err
		},
		"ListBotDeliveries": func() error {
			_, err := s.ListBotDeliveries(ctx, BotDeliveryFilter{BotID: "b", Statuses: []string{DeliveryQueued}, Limit: 5})
			return err
		},
		"ClaimBotTurn": func() error {
			_, err := s.ClaimBotTurn(ctx, "b", BotClaimLimits{})
			return err
		},
		"StartBotTurn":            func() error { return s.StartBotTurn(ctx, "d") },
		"FinishBotTurn":           func() error { return s.FinishBotTurn(ctx, BotTurnEnd{TurnID: "d", Reply: &BotMessage{}}) },
		"CancelQueuedBotDelivery": func() error { return s.CancelQueuedBotDelivery(ctx, "d", "x") },
		"InterruptBotDeliveries": func() error {
			_, err := s.InterruptBotDeliveries(ctx, "x")
			return err
		},
		"CloseBotThread": func() error { return s.CloseBotThread(ctx, "t", "x") },
		"CloseIdleBotThreads": func() error {
			_, err := s.CloseIdleBotThreads(ctx, time.Now())
			return err
		},
		"BotsWithQueuedDeliveries": func() error {
			_, err := s.BotsWithQueuedDeliveries(ctx)
			return err
		},
		"LastBotTurnEnding": func() error {
			_, err := s.LastBotTurnEnding(ctx, "t")
			return err
		},
		"PutRemoteHost": func() error { return s.PutRemoteHost(ctx, &RemoteHostRow{Alias: "a"}) },
		"GetRemoteHost": func() error {
			_, err := s.GetRemoteHost(ctx, "a")
			return err
		},
		"ListRemoteHosts": func() error {
			_, err := s.ListRemoteHosts(ctx)
			return err
		},
		"DeleteRemoteHost": func() error { return s.DeleteRemoteHost(ctx, "a") },
		"WakeRun":          func() error { return s.WakeRun(ctx, "r") },
		"OpenAwait": func() error {
			_, err := s.OpenAwait(ctx, &StepAwait{RunID: "r", StepID: "s"})
			return err
		},
		"ListAwaits": func() error {
			_, err := s.ListAwaits(ctx, "r")
			return err
		},
		"ResolveAwait": func() error {
			_, err := s.ResolveAwait(ctx, "r", "s", AwaitMatched, "d", "{}", "")
			return err
		},
		"GetAwait": func() error {
			_, err := s.GetAwait(ctx, "r", "s")
			return err
		},
		"ListWaitingAwaits": func() error {
			_, err := s.ListWaitingAwaits(ctx, "i", "e")
			return err
		},
		"CancelAwaits":      func() error { return s.CancelAwaits(ctx, "r") },
		"AddDeliveryEvents": func() error { return s.AddDeliveryEvents(ctx, []DeliveryEvent{{DeliveryID: "d"}}) },
		"ListDeliveryEventsSince": func() error {
			_, err := s.ListDeliveryEventsSince(ctx, "i", "e", "", time.Time{})
			return err
		},
		"OpenApproval": func() error {
			_, err := s.OpenApproval(ctx, "r", "s", "m")
			return err
		},
		"ListApprovals": func() error {
			_, err := s.ListApprovals(ctx, "r")
			return err
		},
		"DecideApproval": func() error {
			_, err := s.DecideApproval(ctx, "r", "s", ApprovalApproved, "a", "")
			return err
		},
		"PendingMigrations": func() error {
			_, err := s.PendingMigrations(ctx)
			return err
		},
		"CreateDelivery": func() error { return s.CreateDelivery(ctx, &Delivery{}) },
		"FinishDelivery": func() error { return s.FinishDelivery(ctx, "d", "ok", "", "", "") },
		"GetDelivery": func() error {
			_, err := s.GetDelivery(ctx, "d")
			return err
		},
		"FindProcessedDelivery": func() error {
			_, err := s.FindProcessedDelivery(ctx, "i", "k", "", "w", "")
			return err
		},
		"PruneDeliveries": func() error {
			_, err := s.PruneDeliveries(ctx, time.Now(), 10)
			return err
		},
		"ListDeliveries": func() error {
			_, err := s.ListDeliveries(ctx, DeliveryFilter{})
			return err
		},
		"EnsureWebhookToken": func() error {
			_, err := s.EnsureWebhookToken(ctx, "w", func() string { return "t" })
			return err
		},
		"ListWebhookTokens": func() error {
			_, err := s.ListWebhookTokens(ctx)
			return err
		},
		"RotateWebhookToken": func() error { return s.RotateWebhookToken(ctx, "w", "t") },
		"ListCronStates": func() error {
			_, err := s.ListCronStates(ctx)
			return err
		},
		"PutMemories": func() error {
			return s.PutMemories(ctx, []MemoryBundle{{Memory: &MemoryRow{ProjectID: "p"}}})
		},
		"ListMemories": func() error {
			_, err := s.ListMemories(ctx, f)
			return err
		},
		"TermPostings": func() error {
			_, _, err := s.TermPostings(ctx, "p", "t", 1)
			return err
		},
		"SearchMemoryTerms": func() error {
			_, err := s.SearchMemoryTerms(ctx, f, []string{"t"})
			return err
		},
		"FilterMemoryIDs": func() error {
			_, err := s.FilterMemoryIDs(ctx, f, []string{"x"})
			return err
		},
		"MemoryCorpusStats": func() error {
			_, _, err := s.MemoryCorpusStats(ctx, f)
			return err
		},
		"ListMemoryKeys": func() error {
			_, err := s.ListMemoryKeys(ctx, "p", "ingest")
			return err
		},
		"DeleteMemories": func() error { return s.DeleteMemories(ctx, "p", []string{"x"}) },
		"AcceptHandoff": func() error {
			_, err := s.AcceptHandoff(ctx, "p", "x", "me", time.Now())
			return err
		},
		"ListMemoryEdges": func() error {
			_, err := s.ListMemoryEdges(ctx, "p", "x")
			return err
		},
		"ExpiredMemoryIDs": func() error {
			_, err := s.ExpiredMemoryIDs(ctx, time.Now(), 0)
			return err
		},
		"CreatePreview": func() error { return s.CreatePreview(ctx, &PreviewInstance{}) },
		"UpdatePreview": func() error { return s.UpdatePreview(ctx, &PreviewInstance{ID: "x"}) },
		"ListPreviews": func() error {
			_, err := s.ListPreviews(ctx)
			return err
		},
		"PreviewAllowances": func() error {
			_, err := s.PreviewAllowances(ctx, "/w")
			return err
		},
		"CreateRun": func() error { return s.CreateRun(ctx, &Run{}, nil) },
		"EnqueueRun": func() error {
			_, err := s.EnqueueRun(ctx, &Run{Concurrency: "forbid"}, nil)
			return err
		},
		"GetRun": func() error {
			_, err := s.GetRun(ctx, "r")
			return err
		},
		"ListRuns": func() error {
			_, err := s.ListRuns(ctx, RunFilter{})
			return err
		},
		"ClaimRun": func() error {
			_, err := s.ClaimRun(ctx, "runner")
			return err
		},
		"EnqueueCall": func() error {
			_, err := s.EnqueueCall(ctx, &Run{}, nil, CallBooking{MaxRunsPerRoot: 1})
			return err
		},
		"ActiveChildren": func() error {
			_, err := s.ActiveChildren(ctx, "r")
			return err
		},
		"ActiveDescendants": func() error {
			_, err := s.ActiveDescendants(ctx, "r")
			return err
		},
		"SetRunSession": func() error { return s.SetRunSession(ctx, "r", "s") },
		"FinishRun":     func() error { return s.FinishRun(ctx, "r", RunSucceeded, "") },
		"RequestCancel": func() error {
			_, err := s.RequestCancel(ctx, "r")
			return err
		},
		"CountRunsByStatus": func() error {
			_, err := s.CountRunsByStatus(ctx)
			return err
		},
		"GetStepRuns": func() error {
			_, err := s.GetStepRuns(ctx, "r")
			return err
		},
		"UpdateStepRun": func() error { return s.UpdateStepRun(ctx, &StepRun{RunID: "r", StepID: "s"}) },
		"LastLogChunk": func() error {
			_, err := s.LastLogChunk(ctx, "r", "s", 1)
			return err
		},
		"ListLogChunks": func() error {
			_, err := s.ListLogChunks(ctx, "r", "s", 1)
			return err
		},
		"ActiveWorkflows": func() error {
			_, err := s.ActiveWorkflows(ctx)
			return err
		},
		"PutSecret": func() error { return s.PutSecret(ctx, &SecretRow{Name: "n"}) },
		"GetSecret": func() error {
			_, err := s.GetSecret(ctx, "n")
			return err
		},
		"ListSecrets": func() error {
			_, err := s.ListSecrets(ctx)
			return err
		},
		"DeleteSecret": func() error { return s.DeleteSecret(ctx, "n") },
		"UpsertProject": func() error {
			_, err := s.UpsertProject(ctx, &Project{RootPath: "/r"})
			return err
		},
		"ListProjects": func() error {
			_, err := s.ListProjects(ctx)
			return err
		},
		"UpdateSession": func() error { return s.UpdateSession(ctx, &SessionRow{ID: "s"}) },
		"ListSessions": func() error {
			_, err := s.ListSessions(ctx, SessionFilter{})
			return err
		},
		"TransitionSession": func() error {
			_, err := s.TransitionSession(ctx, "s", "running", "created")
			return err
		},
		"DeleteSession": func() error { return s.DeleteSession(ctx, "s") },
		"GetPinnedImage": func() error {
			_, err := s.GetPinnedImage(ctx, "ref")
			return err
		},
		"ListPinnedImages": func() error {
			_, err := s.ListPinnedImages(ctx)
			return err
		},
		"GetSessionRepo": func() error {
			_, err := s.GetSessionRepo(ctx, "s", "r", "v")
			return err
		},
		"ListSessionRepos": func() error {
			_, err := s.ListSessionRepos(ctx, "s")
			return err
		},
		"CreateToken": func() error {
			_, err := s.CreateToken(ctx, "n", "h", "admin")
			return err
		},
		"ListTokens": func() error {
			_, err := s.ListTokens(ctx)
			return err
		},
		"RevokeToken": func() error { return s.RevokeToken(ctx, "n") },
		"GetUISession": func() error {
			_, err := s.GetUISession(ctx, "id", UISession)
			return err
		},
		"ConsumeUILoginCode": func() error {
			_, err := s.ConsumeUILoginCode(ctx, "id")
			return err
		},
		"PurgeUISessions": func() error {
			_, err := s.PurgeUISessions(ctx)
			return err
		},
		"PutUsageSnapshots": func() error { return s.PutUsageSnapshots(ctx, []UsageSnapshot{{}}) },
		"ListUsageSnapshots": func() error {
			_, err := s.ListUsageSnapshots(ctx, "2026-01-01")
			return err
		},
		"ApplyWorkflow": func() error {
			_, err := s.ApplyWorkflow(ctx, "w", "y", "{}", "me")
			return err
		},
		"ListWorkflows": func() error {
			_, err := s.ListWorkflows(ctx)
			return err
		},
		"SetWorkflowStatus": func() error { return s.SetWorkflowStatus(ctx, "w", WorkflowDisabled) },
		"SetWebhook":        func() error { return s.SetWebhook(ctx, "w", "t", nil) },
		"DeleteWorkflow": func() error {
			_, err := s.DeleteWorkflow(ctx, "w")
			return err
		},
		"ListWorkflowVersions": func() error {
			_, err := s.ListWorkflowVersions(ctx, "w")
			return err
		},
		"GetWorkflowVersion": func() error {
			_, err := s.GetWorkflowVersion(ctx, "w", 1)
			return err
		},
	}
	for name, call := range calls {
		err := call()
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a closed database: %v", name, err)
		}
	}
}
