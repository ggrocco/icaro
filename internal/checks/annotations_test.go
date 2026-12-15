package checks

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeAnnotations(t *testing.T) {
	ok := map[string]any{"path": "src/./a.go", "start_line": "3", "end_line": 5.0, "level": "Warning", "title": "lint", "message": "m"}
	kept, dropped := DecodeAnnotations([]any{ok})
	if len(dropped) != 0 || len(kept) != 1 {
		t.Fatal(kept, dropped)
	}
	want := map[string]any{"path": "src/a.go", "start_line": 3.0, "end_line": 5.0, "annotation_level": "warning", "title": "lint", "message": "m"}
	if b, _ := json.Marshal(kept[0]); string(b) != mustJSON(want) {
		t.Fatalf("%s", b)
	}
	cases := []struct {
		entry any
		why   string
	}{
		{"x", "a string, not an object"},
		{map[string]any{"start_line": 1.0, "level": "notice", "message": "m"}, "no path"},
		{map[string]any{"path": "/etc/passwd", "start_line": 1.0, "level": "notice", "message": "m"}, "is absolute"},
		{map[string]any{"path": "a/../../b", "start_line": 1.0, "level": "notice", "message": "m"}, "leaves the repository"},
		{map[string]any{"path": `a\b`, "start_line": 1.0, "level": "notice", "message": "m"}, "is not a repository path"},
		{map[string]any{"path": "https://evil.example/x", "start_line": 1.0, "level": "notice", "message": "m"}, "is not a repository path"},
		{map[string]any{"path": "./", "start_line": 1.0, "level": "notice", "message": "m"}, "names no file"},
		{map[string]any{"path": strings.Repeat("a", 1025), "start_line": 1.0, "level": "notice", "message": "m"}, "longer than"},
		{map[string]any{"path": "a", "level": "notice", "message": "m"}, "no start_line"},
		{map[string]any{"path": "a", "start_line": 0.0, "level": "notice", "message": "m"}, "is not a line number"},
		{map[string]any{"path": "a", "start_line": 1.5, "level": "notice", "message": "m"}, "is not a line number"},
		{map[string]any{"path": "a", "start_line": "12abc", "level": "notice", "message": "m"}, "is not a number"},
		{map[string]any{"path": "a", "start_line": true, "level": "notice", "message": "m"}, "is a boolean"},
		{map[string]any{"path": "a", "start_line": 5.0, "end_line": 4.0, "level": "notice", "message": "m"}, "is before start_line"},
		{map[string]any{"path": "a", "start_line": 5.0, "end_line": "x", "level": "notice", "message": "m"}, "end_line \"x\""},
		{map[string]any{"path": "a", "start_line": 1.0, "level": "fatal", "message": "m"}, `level "fatal"`},
		{map[string]any{"path": "a", "start_line": 1.0, "level": "notice", "message": " "}, "no message"},
	}
	for _, c := range cases {
		kept, dropped := DecodeAnnotations([]any{c.entry})
		if len(kept) != 0 || len(dropped) != 1 || !strings.Contains(dropped[0], c.why) {
			t.Errorf("%v: %v %v", c.entry, kept, dropped)
		}
	}
	// annotation_level is accepted too; info and error are spellings.
	if kept, _ := DecodeAnnotations(`[{"path":"a","start_line":1,"annotation_level":"error","message":"m"},{"path":"a","start_line":1,"level":"info","message":"m"}]`); len(kept) != 2 ||
		kept[0]["annotation_level"] != "failure" || kept[1]["annotation_level"] != "notice" {
		t.Fatal(kept)
	}
	// Long text is cut on a rune boundary.
	kept, _ = DecodeAnnotations([]any{map[string]any{"path": "a", "start_line": 1, "level": "notice", "message": "m", "title": strings.Repeat("é", 200)}})
	if title := kept[0]["title"].(string); len(title) > maxAnnotationTitle || !strings.HasPrefix(title, "é") || strings.ContainsRune(title, '�') {
		t.Fatalf("%q", title)
	}
	for _, v := range []any{nil, "", "  "} {
		if kept, dropped := DecodeAnnotations(v); kept != nil || dropped != nil {
			t.Errorf("%v is nothing", v)
		}
	}
	if _, dropped := DecodeAnnotations("{"); len(dropped) != 1 || !strings.Contains(dropped[0], "not a JSON list") {
		t.Fatal(dropped)
	}
	if _, dropped := DecodeAnnotations(map[string]any{}); len(dropped) != 1 || !strings.Contains(dropped[0], "an object, not a list") {
		t.Fatal(dropped)
	}
	big := make([]any, maxAnnotationEntries+3)
	for i := range big {
		big[i] = ok
	}
	if kept, dropped := DecodeAnnotations(big); len(kept) != maxAnnotationEntries || len(dropped) != 1 || !strings.Contains(dropped[0], "3 entries past") {
		t.Fatal(len(kept), dropped)
	}
	for v, want := range map[any]string{1.0: "number", true: "boolean"} {
		if got := kind(v); got != want {
			t.Errorf("kind(%v) = %s", v, got)
		}
	}
	if kind(nil) != "null" || kind([]any{}) != "list" {
		t.Fatal("kind")
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// FuzzDecodeAnnotations feeds step output, which is untrusted, to the
// decoder: it never panics, and what it keeps fits the shape.
func FuzzDecodeAnnotations(f *testing.F) {
	for _, s := range []string{
		`[{"path":"a.go","start_line":1,"level":"warning","message":"m"}]`,
		`[{"path":"../x","start_line":1,"level":"warning","message":"m"}]`,
		`[{"path":"a","start_line":"7","end_line":9,"annotation_level":"error","title":"t","message":"m"}]`,
		`[1, "x", null, {}]`, `{}`, `"x"`, ``, `[`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		kept, _ := DecodeAnnotations(s)
		for _, a := range kept {
			p := a["path"].(string)
			if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "..") && strings.Contains("/"+p+"/", "/../") {
				t.Fatalf("path %q", p)
			}
			start, end := a["start_line"].(float64), a["end_line"].(float64)
			if start < 1 || end < start {
				t.Fatalf("lines %v %v", start, end)
			}
			if _, ok := annotationLevels[a["annotation_level"].(string)]; !ok {
				t.Fatalf("level %v", a["annotation_level"])
			}
			if len(a["message"].(string)) > maxAnnotationMessage {
				t.Fatal("message too long")
			}
		}
	})
}
