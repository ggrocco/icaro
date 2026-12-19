package localcmd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"icaro/internal/apiclient"
)

func fastLeaseRetry(t *testing.T) {
	t.Helper()
	r, m := leaseRetry, leaseRetryMax
	leaseRetry, leaseRetryMax = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { leaseRetry, leaseRetryMax = r, m })
}

func TestHoldTerminalRetakesTheLease(t *testing.T) {
	fastLeaseRetry(t)
	var tries atomic.Int32
	holding := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch tries.Add(1) {
		case 1: // the daemon restarts: the lease ends
			_, _ = fmt.Fprint(w, "event: held\n\n")
		case 2: // the new daemon is still starting
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"error":"starting"}`)
		case 3: // the session is not back yet
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprint(w, `{"error":"reconciling"}`)
		default:
			_, _ = fmt.Fprint(w, "event: held\n\n")
			w.(http.Flusher).Flush()
			holding <- struct{}{}
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	stop := holdTerminal(context.Background(), apiclient.New(srv.URL, ""), "s1")
	select {
	case <-holding:
	case <-time.After(10 * time.Second):
		t.Fatalf("the lease was not taken again (%d tries)", tries.Load())
	}
	stop()
	if n := tries.Load(); n != 4 {
		t.Fatalf("tries = %d", n)
	}
}

func TestHoldTerminalGivesUp(t *testing.T) {
	fastLeaseRetry(t)
	for _, code := range []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden} {
		var tries atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			tries.Add(1)
			w.WriteHeader(code)
			_, _ = fmt.Fprint(w, `{"error":"no"}`)
		}))
		stop := holdTerminal(context.Background(), apiclient.New(srv.URL, ""), "s1")
		time.Sleep(20 * time.Millisecond)
		stop()
		srv.Close()
		if n := tries.Load(); n != 1 {
			t.Errorf("%d: tries = %d, want 1", code, n)
		}
	}
	// Stopped while waiting to retry.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	leaseRetry = time.Hour
	stop := holdTerminal(context.Background(), apiclient.New(srv.URL, ""), "s1")
	time.Sleep(20 * time.Millisecond)
	stop()
}

// An attached shell holds its session's terminal lease while docker runs.
func TestShHoldsATerminalLease(t *testing.T) {
	fastLeaseRetry(t)
	seen := fakeDaemon(t, map[string]any{
		"GET /api/v1/sessions/s1/exec":      sessionExec,
		"POST /api/v1/sessions/s1/terminal": map[string]string{}, // ends at once: taken again
	})
	recordRuns(t, nil)
	leased := false
	withMachine(t, func(m *machine) {
		m.run = func(context.Context, string, []string, []string) error {
			deadline := time.Now().Add(10 * time.Second)
			for !leased && time.Now().Before(deadline) {
				for _, s := range seen() {
					leased = leased || s == "POST /api/v1/sessions/s1/terminal"
				}
				time.Sleep(time.Millisecond)
			}
			return nil
		}
	})
	mustCLI(t, "sh", "s1")
	if !leased {
		t.Fatalf("no terminal lease while the shell ran: %v", seen())
	}
}
