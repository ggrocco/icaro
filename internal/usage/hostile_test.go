//go:build unix

package usage

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A profile home holds every session's home layer, and the agent wrote
// those. The daemon scans them at start, hourly and on every usage
// request, so nothing in a layer may hang the scan, keep it reading, or
// make it read a transcript outside the home.

const (
	goodModel = "claude-sonnet-4-20250514"
	hostModel = "claude-host-only"
)

func line(model string) string {
	return `{"type":"assistant","timestamp":"2025-03-02T12:00:00.000Z","requestId":"r-` + model +
		`","message":{"id":"m-` + model + `","model":"` + model + `","usage":{"input_tokens":1,"output_tokens":1}}}` + "\n"
}

// within fails the test when fn has not returned after a few seconds,
// instead of hanging the test binary.
func within(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the usage scan did not finish")
	}
}

func TestCollectSurvivesHostileTranscripts(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, proj, outside string){
		"fifo": func(t *testing.T, proj, _ string) {
			if err := syscall.Mkfifo(filepath.Join(proj, "x.jsonl"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"endless device": func(t *testing.T, proj, _ string) {
			mustLink(t, "/dev/urandom", filepath.Join(proj, "x.jsonl"))
		},
		"host transcript": func(t *testing.T, proj, outside string) {
			mustLink(t, filepath.Join(outside, "host.jsonl"), filepath.Join(proj, "x.jsonl"))
		},
		"relative escape": func(t *testing.T, proj, outside string) {
			rel, err := filepath.Rel(proj, filepath.Join(outside, "host.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			mustLink(t, rel, filepath.Join(proj, "x.jsonl"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			homes := t.TempDir()
			proj := filepath.Join(homes, "claude", "sessions", "S", "upper", ".claude", "projects", "p")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(proj, "good.jsonl"), []byte(line(goodModel)), 0o600); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "host.jsonl"), []byte(line(hostModel)), 0o600); err != nil {
				t.Fatal(err)
			}
			plant(t, proj, outside)

			p := &ClaudeCode{Roots: ProfileRoots(homes)}
			var recs []Record
			within(t, func() { recs = Collect(context.Background(), []Provider{p}, since(), time.UTC) })
			if r := find(recs, "profile:claude", goodModel); r == nil || r.Messages != 1 {
				t.Fatalf("the session's own transcript must still count: %+v", recs)
			}
			if find(recs, "profile:claude", hostModel) != nil {
				t.Fatalf("a transcript outside the home was read: %+v", recs)
			}
			for _, r := range recs {
				if r.Error != "" {
					t.Fatalf("a planted file is skipped, not an error for the whole profile: %+v", r)
				}
			}
		})
	}
}

// A symlink that stays inside the home is ordinary layout and is read.
func TestCollectFollowsSymlinksInsideTheRoot(t *testing.T) {
	t.Parallel()
	homes := t.TempDir()
	home := filepath.Join(homes, "claude")
	proj := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	// Blank and non-record lines in a transcript are skipped.
	if err := os.WriteFile(filepath.Join(home, "kept.jsonl"), []byte("\nnot a record\n"+line(goodModel)), 0o600); err != nil {
		t.Fatal(err)
	}
	mustLink(t, "../../../kept.jsonl", filepath.Join(proj, "s.jsonl"))
	recs := Collect(context.Background(), []Provider{&ClaudeCode{Roots: ProfileRoots(homes)}}, since(), time.UTC)
	if r := find(recs, "profile:claude", goodModel); r == nil || r.Messages != 1 {
		t.Fatalf("%+v", recs)
	}
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
