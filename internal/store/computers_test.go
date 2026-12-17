package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestComputers(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		n := 0
		Now = func() time.Time { n++; return t0.Add(time.Duration(n) * time.Second) }
		defer func() { Now = time.Now }()

		c, err := s.EnsureComputer(ctx, ComputerOwnerBot, "b_1", "web")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(c.ID, "c_") || c.Status != ComputerStopped || c.Profile != "web" || c.Image != "" || c.LastUsedAt != nil {
			t.Fatalf("a new computer: %+v", c)
		}
		// One per owner: ensuring again returns the same row, profile kept.
		again, err := s.EnsureComputer(ctx, ComputerOwnerBot, "b_1", "other")
		if err != nil || again.ID != c.ID || again.Profile != "web" {
			t.Fatalf("ensure again: %+v %v", again, err)
		}
		sess, err := s.EnsureComputer(ctx, ComputerOwnerSession, "b_1", "web")
		if err != nil || sess.ID == c.ID {
			t.Fatalf("owners of different kinds have their own computers: %+v %v", sess, err)
		}

		// Moves are compare-and-set from the listed statuses.
		c.Status, c.Image, c.Runtime, c.ContainerID, c.ProxyID, c.Network = ComputerStarting, "img@sha256:abc", "runsc", "ctr", "prx", "icaro-computer-b_1"
		if err := s.UpdateComputer(ctx, c, ComputerStopped); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateComputer(ctx, c, ComputerStopped); !errors.Is(err, ErrConflict) {
			t.Fatalf("a stale move is a conflict: %v", err)
		}
		if err := s.UpdateComputer(ctx, &ComputerRow{ID: "c_missing"}, ComputerStopped); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
		if err := s.UpdateComputer(ctx, c); err == nil {
			t.Fatal("a move needs a status to move from")
		}
		c.Status, c.Route = ComputerRunning, "app.localhost:8080=icaro-app-1a2b3c4d-web:3000"
		if err := s.UpdateComputer(ctx, c, ComputerStarting); err != nil {
			t.Fatal(err)
		}
		used := t0.Add(time.Hour)
		if err := s.TouchComputer(ctx, c.ID, used); err != nil {
			t.Fatal(err)
		}
		if err := s.TouchComputer(ctx, "c_missing", used); !errors.Is(err, ErrNotFound) {
			t.Fatalf("touch missing: %v", err)
		}
		got, err := s.GetComputerByOwner(ctx, ComputerOwnerBot, "b_1")
		if err != nil || got.Status != ComputerRunning || got.Image != "img@sha256:abc" || got.Runtime != "runsc" || got.ContainerID != "ctr" ||
			got.ProxyID != "prx" || got.Network != "icaro-computer-b_1" || got.Route != c.Route || got.LastUsedAt == nil || !got.LastUsedAt.Equal(used) {
			t.Fatalf("get by owner: %+v %v", got, err)
		}
		if _, err := s.GetComputerByOwner(ctx, ComputerOwnerBot, "b_2"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing owner: %v", err)
		}
		running, err := s.ListComputers(ctx, ComputerRunning, ComputerStarting)
		if err != nil || len(running) != 1 || running[0].ID != c.ID {
			t.Fatalf("list running: %+v %v", running, err)
		}
		all, err := s.ListComputers(ctx)
		if err != nil || len(all) != 2 || all[0].ID != c.ID || all[1].ID != sess.ID {
			t.Fatalf("list all, oldest first: %+v %v", all, err)
		}

		if err := s.DeleteComputer(ctx, sess.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteComputer(ctx, sess.ID); err != nil {
			t.Fatalf("deleting a missing computer: %v", err)
		}
		if _, err := s.GetComputer(ctx, sess.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	})
}

func TestTakeovers(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		n := 0
		Now = func() time.Time { n++; return t0.Add(time.Duration(n) * time.Second) }
		defer func() { Now = time.Now }()
		c, err := s.EnsureComputer(ctx, ComputerOwnerBot, "b_1", "web")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.OpenTakeover(ctx, c.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("no takeover yet: %v", err)
		}

		// A bot's request waits for a person.
		req := &TakeoverRow{ComputerID: c.ID, RequestedBy: "b_1", DeliveryID: "d1", Tab: "t1", Message: "Solve the captcha", Actor: "ignored"}
		if err := s.RequestTakeover(ctx, req); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(req.ID, "tk_") || req.Status != TakeoverRequested || req.Actor != "" || req.StartedAt != nil {
			t.Fatalf("a request: %+v", req)
		}
		if err := s.RequestTakeover(ctx, &TakeoverRow{ComputerID: c.ID, RequestedBy: "b_1", DeliveryID: "d2"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("one open takeover per computer: %v", err)
		}

		// A person takes the request; a second person cannot.
		at := t0.Add(time.Hour)
		lease, err := s.TakeControl(ctx, c.ID, "ana", at)
		if err != nil || lease.ID != req.ID || lease.Status != TakeoverActive || lease.Actor != "ana" || lease.DeliveryID != "d1" || !lease.StartedAt.Equal(at) {
			t.Fatalf("take the request: %+v %v", lease, err)
		}
		if _, err := s.TakeControl(ctx, c.ID, "bo", at); !errors.Is(err, ErrConflict) {
			t.Fatalf("a held lease: %v", err)
		}
		active, err := s.ListActiveTakeovers(ctx)
		if err != nil || len(active) != 1 || active[0].ID != req.ID {
			t.Fatalf("active: %+v %v", active, err)
		}

		end := at.Add(time.Minute)
		ended, err := s.EndTakeover(ctx, lease.ID, TakeoverReturned, end, TakeoverActive)
		if err != nil || ended.Status != TakeoverEnded || ended.Outcome != TakeoverReturned || !ended.EndedAt.Equal(end) || ended.Actor != "ana" {
			t.Fatalf("return: %+v %v", ended, err)
		}
		if _, err := s.EndTakeover(ctx, lease.ID, TakeoverCancelled, end, TakeoverActive, TakeoverRequested); !errors.Is(err, ErrConflict) {
			t.Fatalf("ending twice: %v", err)
		}
		if _, err := s.EndTakeover(ctx, "tk_missing", TakeoverCancelled, end, TakeoverActive); !errors.Is(err, ErrNotFound) {
			t.Fatalf("ending a missing one: %v", err)
		}
		if _, err := s.EndTakeover(ctx, lease.ID, TakeoverCancelled, end); err == nil {
			t.Fatal("ending needs a status to move from")
		}

		// A person takes control unasked: a takeover of their own.
		own, err := s.TakeControl(ctx, c.ID, "bo", end)
		if err != nil || own.ID == req.ID || own.RequestedBy != "bo" || own.DeliveryID != "" || own.Status != TakeoverActive {
			t.Fatalf("take unasked: %+v %v", own, err)
		}
		open, err := s.OpenTakeover(ctx, c.ID)
		if err != nil || open.ID != own.ID {
			t.Fatalf("open: %+v %v", open, err)
		}
		if _, err := s.EndTakeover(ctx, own.ID, TakeoverExpired, end.Add(30*time.Minute), TakeoverActive); err != nil {
			t.Fatal(err)
		}
		// A request nobody took can be cancelled.
		late := &TakeoverRow{ComputerID: c.ID, RequestedBy: "b_1", DeliveryID: "d3"}
		if err := s.RequestTakeover(ctx, late); err != nil {
			t.Fatal(err)
		}
		if got, err := s.EndTakeover(ctx, late.ID, TakeoverCancelled, end, TakeoverRequested); err != nil || got.StartedAt != nil || got.Actor != "" {
			t.Fatalf("cancel a request: %+v %v", got, err)
		}

		// The person's own takeover was created at the time it was taken,
		// after the requests' clock times.
		all, err := s.ListTakeovers(ctx, c.ID, 0)
		if err != nil || len(all) != 3 || all[0].ID != own.ID || all[1].ID != late.ID || all[2].ID != req.ID {
			t.Fatalf("history, newest first: %+v %v", all, err)
		}
		if top, err := s.ListTakeovers(ctx, c.ID, 1); err != nil || len(top) != 1 || top[0].ID != own.ID {
			t.Fatalf("limited: %+v %v", top, err)
		}
		if _, err := s.GetTakeover(ctx, "tk_missing"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if err := s.DeleteComputer(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		if all, err := s.ListTakeovers(ctx, c.ID, 0); err != nil || len(all) != 0 {
			t.Fatalf("takeovers go with their computer: %+v %v", all, err)
		}
	})
}

func TestComputerTabs(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		n := 0
		Now = func() time.Time { n++; return t0.Add(time.Duration(n) * time.Second) }
		defer func() { Now = time.Now }()

		c, err := s.EnsureComputer(ctx, ComputerOwnerBot, "b_1", "web")
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.EnsureComputer(ctx, ComputerOwnerBot, "b_2", "web")
		if err != nil {
			t.Fatal(err)
		}
		a := &ComputerTabRow{ComputerID: c.ID, ThreadID: "th_1", TargetID: "T1", URL: "https://a.example/x", Title: "A"}
		b := &ComputerTabRow{ComputerID: c.ID, ThreadID: "th_2", TargetID: "T2", URL: "https://b.example/"}
		x := &ComputerTabRow{ComputerID: other.ID, ThreadID: "th_9"}
		for _, tab := range []*ComputerTabRow{a, b, x} {
			if err := s.CreateComputerTab(ctx, tab); err != nil {
				t.Fatal(err)
			}
		}
		if !strings.HasPrefix(a.ID, "t_") || a.CreatedAt.IsZero() {
			t.Fatalf("a new tab: %+v", a)
		}
		tabs, err := s.ListComputerTabs(ctx, c.ID)
		if err != nil || len(tabs) != 2 || tabs[0].ID != a.ID || tabs[1].ID != b.ID || tabs[0].ThreadID != "th_1" || tabs[0].Title != "A" || tabs[0].Fenced {
			t.Fatalf("tabs, oldest first: %+v %v", tabs, err)
		}

		a.TargetID, a.URL, a.Title, a.Fenced = "", "https://a.example/y", "A2", true
		if err := s.UpdateComputerTab(ctx, a); err != nil {
			t.Fatal(err)
		}
		if tabs, _ = s.ListComputerTabs(ctx, c.ID); tabs[0].TargetID != "" || tabs[0].URL != "https://a.example/y" || tabs[0].Title != "A2" || !tabs[0].Fenced {
			t.Fatalf("updated: %+v", tabs[0])
		}
		if err := s.UpdateComputerTab(ctx, &ComputerTabRow{ID: "t_missing"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("update missing: %v", err)
		}

		if err := s.DeleteComputerTab(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteComputerTab(ctx, b.ID); err != nil {
			t.Fatalf("deleting twice: %v", err)
		}
		if tabs, _ = s.ListComputerTabs(ctx, c.ID); len(tabs) != 1 {
			t.Fatalf("after delete: %+v", tabs)
		}
		if err := s.DeleteComputerTabs(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		if tabs, _ = s.ListComputerTabs(ctx, c.ID); len(tabs) != 0 {
			t.Fatalf("after a reset: %+v", tabs)
		}
		// Tabs go with their computer, and with their bot.
		if err := s.DeleteComputer(ctx, other.ID); err != nil {
			t.Fatal(err)
		}
		if tabs, _ = s.ListComputerTabs(ctx, other.ID); len(tabs) != 0 {
			t.Fatalf("tabs of a deleted computer: %+v", tabs)
		}
	})
}
