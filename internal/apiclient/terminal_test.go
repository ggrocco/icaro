package apiclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHoldTerminal(t *testing.T) {
	var auth, method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, method, path = r.Header.Get("Authorization"), r.Method, r.URL.Path
		switch r.URL.Path {
		case "/api/v1/sessions/gone/terminal":
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":"session not found"}`)
		case "/api/v1/sessions/wait/terminal":
			_, _ = fmt.Fprint(w, "event: held\ndata: {}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			// The daemon stops: the stream ends after the lease was held.
			_, _ = fmt.Fprint(w, "event: held\ndata: {}\n\n: keep-alive\n\nevent: held\n\n")
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")

	held := 0
	if err := c.HoldTerminal(context.Background(), "s 1", func() { held++ }); !errors.Is(err, ErrLeaseEnded) {
		t.Fatalf("ended stream: %v", err)
	}
	if held != 1 || auth != "Bearer tok" || method != http.MethodPost || path != "/api/v1/sessions/s 1/terminal" {
		t.Fatalf("held %d, %q %s %s", held, auth, method, path)
	}
	if err := c.HoldTerminal(context.Background(), "s1", nil); !errors.Is(err, ErrLeaseEnded) {
		t.Fatalf("without held: %v", err)
	}
	var ae *Error
	if err := c.HoldTerminal(context.Background(), "gone", nil); !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
		t.Fatalf("not found: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := c.HoldTerminal(ctx, "wait", func() { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	if err := New("http://127.0.0.1:1", "").HoldTerminal(context.Background(), "s1", nil); err == nil {
		t.Fatal("an unreachable daemon is an error")
	}
	if err := New("http://bad host", "").HoldTerminal(context.Background(), "s1", nil); err == nil {
		t.Fatal("a bad URL is an error")
	}
}
