package session

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"icaro/internal/store"
)

// TestServeMCPPerKind: a session is served its own kind's MCP server and
// no other's: an agent session the memory server, an assist session the
// assistant's, a bot session the bot server, and a run session none
// (Phase 22, criterion 9). An agent step's attempt is served the memory
// server by the step path (steps.go); internal/app pins each server's
// tools.
func TestServeMCPPerKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	served := map[string]chan Identity{"memory": make(chan Identity, 4), "assist": make(chan Identity, 4), "bot": make(chan Identity, 4)}
	e := newEnv(t, 2, func(o *Options) {
		o.Memory, o.Assist, o.Bots = fakeMemory{served["memory"]}, fakeAssist{served["assist"]}, fakeBotTools{served["bot"]}
	})
	proj := &store.Project{ID: "p"}
	for kind, want := range map[string]string{KindAgent: "memory", KindAssist: "assist", KindBot: "bot", KindRun: ""} {
		row := &store.SessionRow{ID: "s_" + kind, Kind: kind, Profile: "claude"}
		if kind == KindBot {
			row.BotID = "b_1"
		}
		if err := os.MkdirAll(filepath.Dir(MemorySocketPath(e.m.layout, row.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		stop, err := e.m.serveMCP(ctx, row, proj, "claude")
		if err != nil {
			t.Fatal(kind, err)
		}
		if (stop == nil) != (want == "") {
			t.Errorf("%s: stop = %v, want a server: %v", kind, stop != nil, want != "")
		}
		for name, ch := range served {
			select {
			case id := <-ch:
				if name != want || id.SessionID != row.ID {
					t.Errorf("%s session served the %s server as %+v", kind, name, id)
				}
			default:
				if name == want {
					t.Errorf("%s session not served the %s server", kind, name)
				}
			}
		}
	}
}
