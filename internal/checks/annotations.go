package checks

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Annotation limits: GitHub's, which bound what any provider gets.
const (
	maxAnnotationPath    = 1024
	maxAnnotationTitle   = 255
	maxAnnotationMessage = 64 * 1024
	maxAnnotationEntries = 10000
)

// annotationLevels maps the levels a step may write to the provider's.
var annotationLevels = map[string]string{
	"notice": "notice", "warning": "warning", "failure": "failure",
	// Common spellings of the same levels in linters' output.
	"info": "notice", "error": "failure",
}

// DecodeAnnotations checks a rendered annotations value against the shape
// of ADR 0061: a list (or its JSON text) of {path, start_line, end_line,
// level, title, message}. It returns the entries that fit, in the form
// sent as check.annotations ({path, start_line, end_line,
// annotation_level, title, message}), and the reasons the others were
// dropped. Step output is untrusted: a path must be relative to the
// repository root, without "..", and nothing becomes a URL.
func DecodeAnnotations(v any) (kept []map[string]any, dropped []string) {
	if s, ok := v.(string); ok {
		if strings.TrimSpace(s) == "" {
			return nil, nil
		}
		var parsed any
		if err := json.Unmarshal([]byte(s), &parsed); err != nil {
			return nil, []string{"annotations are not a JSON list"}
		}
		v = parsed
	}
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, []string{fmt.Sprintf("annotations are %s, not a list", article(kind(v)))}
	}
	if len(list) > maxAnnotationEntries {
		dropped = append(dropped, fmt.Sprintf("%d entries past the first %d", len(list)-maxAnnotationEntries, maxAnnotationEntries))
		list = list[:maxAnnotationEntries]
	}
	for i, e := range list {
		a, err := annotation(e)
		if err != nil {
			dropped = append(dropped, fmt.Sprintf("entry %d: %s", i, err))
			continue
		}
		kept = append(kept, a)
	}
	return kept, dropped
}

func annotation(e any) (map[string]any, error) {
	m, ok := e.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s, not an object", article(kind(e)))
	}
	p, err := annotationPath(m["path"])
	if err != nil {
		return nil, err
	}
	start, err := line(m["start_line"], "start_line")
	if err != nil {
		return nil, err
	}
	end := start
	if m["end_line"] != nil {
		if end, err = line(m["end_line"], "end_line"); err != nil {
			return nil, err
		}
		if end < start {
			return nil, fmt.Errorf("end_line %d is before start_line %d", end, start)
		}
	}
	lvl := m["level"]
	if lvl == nil {
		lvl = m["annotation_level"]
	}
	ls, _ := lvl.(string)
	level, ok := annotationLevels[strings.ToLower(ls)]
	if !ok {
		return nil, fmt.Errorf("level %q is not notice, warning or failure", truncate(ls, 40))
	}
	msg, _ := m["message"].(string)
	if strings.TrimSpace(msg) == "" {
		return nil, fmt.Errorf("no message")
	}
	out := map[string]any{
		"path": p, "start_line": float64(start), "end_line": float64(end),
		"annotation_level": level, "message": truncate(msg, maxAnnotationMessage),
	}
	if t, ok := m["title"].(string); ok && strings.TrimSpace(t) != "" {
		out["title"] = truncate(t, maxAnnotationTitle)
	}
	return out, nil
}

// annotationPath accepts a path relative to the repository root, in
// forward slashes, that does not leave it.
func annotationPath(v any) (string, error) {
	p, ok := v.(string)
	switch {
	case !ok || p == "":
		return "", fmt.Errorf("no path")
	case len(p) > maxAnnotationPath:
		return "", fmt.Errorf("path is longer than %d bytes", maxAnnotationPath)
	case !utf8.ValidString(p) || strings.ContainsAny(p, "\\\x00\r\n") || strings.Contains(p, "://"):
		return "", fmt.Errorf("path %q is not a repository path", truncate(p, 80))
	case strings.HasPrefix(p, "/"):
		return "", fmt.Errorf("path %q is absolute; give it relative to the repository root", truncate(p, 80))
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path %q leaves the repository", truncate(p, 80))
		}
	}
	clean := path.Clean(p)
	if clean == "." {
		return "", fmt.Errorf("path %q names no file", truncate(p, 80))
	}
	return clean, nil
}

// line reads a 1-based line number, from a number or its decimal text.
func line(v any, name string) (int, error) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case int:
		f = float64(n)
	case string:
		var err error
		if f, err = strconv.ParseFloat(strings.TrimSpace(n), 64); err != nil {
			return 0, fmt.Errorf("%s %q is not a number", name, truncate(n, 20))
		}
	case nil:
		return 0, fmt.Errorf("no %s", name)
	default:
		return 0, fmt.Errorf("%s is %s, not a number", name, article(kind(v)))
	}
	if f < 1 || f > math.MaxInt32 || f != math.Trunc(f) {
		return 0, fmt.Errorf("%s %v is not a line number", name, f)
	}
	return int(f), nil
}

func kind(v any) string {
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "list"
	case string:
		return "string"
	case float64, int:
		return "number"
	case bool:
		return "boolean"
	}
	return "null"
}

// article puts "a" or "an" before a kind's name.
func article(k string) string {
	if k == "object" {
		return "an " + k
	}
	return "a " + k
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
