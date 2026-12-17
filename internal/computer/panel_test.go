package computer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/store"
)

func TestPanelTabs(t *testing.T) {
	e := newEnv(t, 2)
	ctx := context.Background()
	owner := e.bot("scout", "web")
	if tabs, err := e.m.Tabs(ctx, owner); err != nil || tabs == nil || len(tabs) != 0 {
		t.Fatalf("a computer that never started has no tabs: %v %v", tabs, err)
	}
	row, err := e.st.EnsureComputer(ctx, owner.Kind, owner.ID, "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range []*store.ComputerTabRow{
		{ComputerID: row.ID, ThreadID: "th_a", TargetID: "T1", URL: "https://shop.example/cart", Title: "Cart\nnow"},
		{ComputerID: row.ID, ThreadID: "th_b", URL: "https://portal.example/", Title: "Portal"},
		{ComputerID: row.ID, ThreadID: "th_a", TargetID: "T3", URL: "https://bank.example/", Fenced: true},
	} {
		if err := e.st.CreateComputerTab(ctx, tab); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond) // opened in order
	}
	tabs, err := e.m.Tabs(ctx, owner)
	if err != nil || len(tabs) != 3 {
		t.Fatalf("every thread's tabs: %v %v", tabs, err)
	}
	want := []struct{ thread, state, origin, title string }{
		{"th_a", "open", "https://shop.example", "Cart now"},
		{"th_b", "closed", "https://portal.example", "Portal"},
		{"th_a", "fenced", "https://bank.example", ""},
	}
	for i, w := range want {
		g := tabs[i]
		if g.Thread != w.thread || g.State != w.state || g.Origin != w.origin || g.Title != w.title || g.Tab == "" || g.CreatedAt.IsZero() {
			t.Errorf("tab %d = %+v, want %+v", i, g, w)
		}
	}
	raw, _ := json.Marshal(tabs[0])
	for _, k := range []string{`"tab":`, `"thread":"th_a"`, `"state":"open"`, `"url":`, `"updated_at":`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("tab JSON %s lacks %s", raw, k)
		}
	}

	e.fs.set("GetComputerByOwner", errFake)
	if _, err := e.m.Tabs(ctx, owner); !errors.Is(err, errFake) {
		t.Errorf("a store failure is the caller's: %v", err)
	}
	e.fs.set("GetComputerByOwner", nil)
	e.fs.set("ListComputerTabs", errFake)
	if _, err := e.m.Tabs(ctx, owner); !errors.Is(err, errFake) {
		t.Errorf("a tab listing failure is the caller's: %v", err)
	}
}

func TestReadLog(t *testing.T) {
	e := newEnv(t, 2)
	owner := e.bot("scout", "web")
	if lines, err := e.m.ReadLog(owner, 10, ""); err != nil || lines == nil || len(lines) != 0 {
		t.Fatalf("a log not written yet has no lines: %v %v", lines, err)
	}
	if _, err := e.m.ReadLog(Owner{Kind: store.ComputerOwnerBot, ID: "../x"}, 10, ""); !errors.Is(err, ErrNoComputer) {
		t.Errorf("an owner without directories: %v", err)
	}
	path, _ := e.m.LogPath(owner)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	line := func(l LogLine) {
		raw, _ := json.Marshal(l)
		b.Write(raw)
		b.WriteByte('\n')
	}
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	line(LogLine{Time: t0, Thread: "th_a", Tool: ToolBrowserOpen, Tab: "t1", Origin: "https://shop.example", Outcome: "ok"})
	b.WriteString("{\"time\":\"2026-01-02T03:04:06Z\",\"tool\":\"browser_cl\n") // cut short
	b.WriteString("\n")
	b.WriteString("{}\n") // no tool
	line(LogLine{Time: t0.Add(time.Second), Thread: "th_b", Tool: ToolBrowserType, Target: "textbox Search", Text: "socks", Outcome: "ok"})
	line(LogLine{Time: t0.Add(2 * time.Second), Thread: "th_a", Tool: ToolBrowserClick, Target: "button Buy", Step: 2, Outcome: "error: covered"})
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	lines, err := e.m.ReadLog(owner, 10, "")
	if err != nil || len(lines) != 3 {
		t.Fatalf("the parsed lines: %v %v", lines, err)
	}
	if lines[0].Tool != ToolBrowserOpen || lines[2].Outcome != "error: covered" || lines[2].Step != 2 || !lines[0].Time.Equal(t0) {
		t.Errorf("oldest first, as written: %+v", lines)
	}
	if lines, _ := e.m.ReadLog(owner, 2, ""); len(lines) != 2 || lines[0].Tool != ToolBrowserType || lines[1].Tool != ToolBrowserClick {
		t.Errorf("the last two: %+v", lines)
	}
	if lines, _ := e.m.ReadLog(owner, 10, "th_a"); len(lines) != 2 || lines[0].Tool != ToolBrowserOpen || lines[1].Tool != ToolBrowserClick {
		t.Errorf("one thread's: %+v", lines)
	}
	if lines, _ := e.m.ReadLog(owner, 1, "th_a"); len(lines) != 1 || lines[0].Tool != ToolBrowserClick {
		t.Errorf("one thread's last: %+v", lines)
	}
	if lines, _ := e.m.ReadLog(owner, -3, ""); len(lines) != 0 {
		t.Errorf("no lines asked for: %+v", lines)
	}

	// A long log is read from its tail: the line the tail starts inside is
	// not a line, and no more than MaxLogLines come back.
	var long strings.Builder
	pad := strings.Repeat("x", 300)
	for i := 0; long.Len() < logTail+4096; i++ {
		raw, _ := json.Marshal(LogLine{Time: t0, Tool: ToolBrowserNavigate, Target: pad, Step: i, Outcome: "ok"})
		long.Write(raw)
		long.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(long.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err = e.m.ReadLog(owner, MaxLogLines*10, "")
	if err != nil || len(lines) != MaxLogLines {
		t.Fatalf("capped at %d: %d %v", MaxLogLines, len(lines), err)
	}
	if lines[MaxLogLines-1].Step <= lines[0].Step {
		t.Errorf("oldest first: %d then %d", lines[0].Step, lines[MaxLogLines-1].Step)
	}

	if err := os.Chmod(path, 0); err == nil && os.Geteuid() != 0 {
		if _, err := e.m.ReadLog(owner, 1, ""); err == nil {
			t.Error("an unreadable log is an error")
		}
	}
}
