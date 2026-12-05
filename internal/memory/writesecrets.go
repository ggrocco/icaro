package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"icaro/internal/logs"
)

// Memory is served to every session of a project, whatever its egress
// allowlist, so nothing written to it may carry a credential
// (03-security). Write refuses a request that holds one, naming where and
// what, never the value; the batch paths (Put, Import) redact instead, so
// one bad item does not drop a whole distill run or export. The checks
// are the daemon's known secret values, the log redactor's token patterns
// and ingest's secret-name rules (sensitive.go).

// SecretValues lists the values of the daemon's secrets: the secret
// store, whose Values also returns the vault's (ADR 0049).
type SecretValues interface {
	Values(ctx context.Context) ([]string, error)
}

// SetSecrets gives the engine the secret store whose values writes are
// checked against. Call it before serving.
func (e *Engine) SetSecrets(s SecretValues) { e.secrets = s }

// ErrSecret reports a write refused because it holds a secret.
var ErrSecret = errors.New("memory write holds a secret")

// SecretError says where a refused write holds a secret and what kind of
// secret it is. It never carries the value.
type SecretError struct {
	Field string // title, body, source, link or metadata
	Line  int    // 1-based line of the body; 0 for other fields
	Key   string // the metadata key path ("auth.api_key")
	What  string // "a GitHub token", "a credential assigned to DB_PASSWORD", ...
}

func (e *SecretError) Error() string {
	where := e.Field
	switch {
	case e.Key != "":
		where = fmt.Sprintf("%s key %q", e.Field, e.Key)
	case e.Line > 0:
		where = fmt.Sprintf("%s line %d", e.Field, e.Line)
	}
	return fmt.Sprintf("memory write refused: %s contains %s. Project memory is shared with every session of this project, whatever its egress, so record where the secret is kept (its name, file or variable), never its value", where, e.What)
}

// Unwrap makes a SecretError match ErrSecret and ErrInvalid (a 400 over
// the API).
func (e *SecretError) Unwrap() []error { return []error{ErrSecret, ErrInvalid} }

const whatKnown = "the value of a stored secret or vault entry"

func (e *Engine) knownSecrets(ctx context.Context) ([]string, error) {
	if e.secrets == nil {
		return nil, nil
	}
	v, err := e.secrets.Values(ctx)
	if err != nil {
		// Fail closed: a write that cannot be checked is not stored.
		return nil, fmt.Errorf("memory: cannot check the write against the secret store: %w", err)
	}
	return v, nil
}

// checkWrite returns a *SecretError when req holds a secret. meta is the
// encoded metadata, so what is checked is exactly what would be stored.
func (e *Engine) checkWrite(ctx context.Context, req WriteRequest, meta string) error {
	known, err := e.knownSecrets(ctx)
	if err != nil {
		return err
	}
	for _, f := range []struct{ name, text string }{{"title", req.Title}, {"body", req.Body}, {"source", req.Source}, {"link", req.Link}} {
		if what, at := findSecret(f.text, known); what != "" {
			se := &SecretError{Field: f.name, What: what}
			if f.name == "body" {
				se.Line = 1 + strings.Count(f.text[:at], "\n")
			}
			return se
		}
	}
	var v any
	_ = json.Unmarshal([]byte(meta), &v) // encodeMeta produced it
	var found *SecretError
	walkMeta(v, "", "", func(path, key, val string) bool {
		if what, _ := findSecret(path, known); what != "" {
			// The secret is a key: do not quote the path.
			found = &SecretError{Field: "metadata", What: what}
		} else if what, _ := findSecret(key+": "+val, known); what != "" {
			found = &SecretError{Field: "metadata", Key: path, What: what}
		}
		return found == nil
	})
	if found != nil {
		return found
	}
	return nil
}

// findSecret returns what secret s holds and its byte offset, or "".
func findSecret(s string, known []string) (what string, at int) {
	for _, v := range known {
		if len(v) >= logs.MinSecretLen {
			if i := strings.Index(s, v); i >= 0 {
				return whatKnown, i
			}
		}
	}
	if name, i := logs.FindToken(s); name != "" {
		return name, i
	}
	for _, re := range []*regexp.Regexp{secretAssignment, secretConfigKey} {
		for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
			end := strings.IndexByte(s[m[3]:], '\n')
			if end < 0 {
				end = len(s) - m[3]
			}
			if credentialValue(s[m[3] : m[3]+end]) {
				return "a credential assigned to " + keyName(s[m[2]:m[3]]), m[0]
			}
		}
	}
	return "", -1
}

// credentialValue reports whether the rest of a line after a secret-named
// key looks like a credential, not prose ("Token: rotated weekly"), a
// reference ("$GH_TOKEN", "${{ secrets.X }}") or a placeholder ("<key>",
// "***", "xxxxxxxx"). Redaction needs no such care; a refusal does.
func credentialValue(rest string) bool {
	v := strings.TrimSpace(rest)
	if v == "" {
		return false
	}
	quoted := false
	if q := v[0]; q == '"' || q == '\'' {
		if end := strings.IndexByte(v[1:], q); end >= 0 {
			tail := strings.TrimSpace(v[end+2:])
			if tail != "" && tail != "," && tail != ";" && !strings.HasPrefix(tail, "#") {
				return false
			}
			v, quoted = v[1:end+1], true
		} else {
			v = v[1:]
		}
	}
	if !quoted {
		if i := strings.IndexByte(v, '#'); i > 0 && (v[i-1] == ' ' || v[i-1] == '\t') {
			v = strings.TrimSpace(v[:i]) // a trailing comment
		}
		v = strings.TrimRight(v, ",;")
		if strings.ContainsAny(v, " \t") {
			return false
		}
	}
	if len(v) < logs.MinSecretLen || strings.Contains(v, logs.Redacted) || strings.Contains(v, "...") || strings.Contains(v, "…") {
		return false
	}
	switch v[0] {
	case '$', '<', '{', '%', '[', '(':
		return false
	}
	first, _ := utf8.DecodeRuneInString(v)
	return strings.Trim(v, string(first)) != "" // not one repeated character
}

// keyName is the key of a secret-name rule match ("export GH_TOKEN=").
func keyName(prefix string) string {
	f := strings.Fields(prefix)
	if len(f) > 1 && f[0] == "export" {
		f = f[1:]
	}
	k := strings.TrimRight(strings.Join(f, " "), " \t=:")
	return strings.Trim(k, `"'`)
}

// walkMeta calls fn for every leaf of decoded metadata with its key path
// and its own key (array elements take their parent's); a leaf that is not
// a string, including an empty object or array, has val "". It stops when
// fn returns false.
func walkMeta(v any, path, key string, fn func(path, key, val string) bool) bool {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 && path != "" {
			return fn(path, key, "")
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if !walkMeta(x[k], p, k, fn) {
				return false
			}
		}
		return true
	case []any:
		if len(x) == 0 {
			return fn(path, key, "")
		}
		for _, el := range x {
			if !walkMeta(el, path, key, fn) {
				return false
			}
		}
		return true
	case string:
		return fn(path, key, x)
	}
	return fn(path, key, "")
}

// redactItem removes secrets from an item Put or Import stores, with the
// rules ingest applies to text outside code plus the known values.
func redactItem(it ImportItem, known []string) ImportItem {
	it.Title = redactText(it.Title, "", known...)
	it.Body = redactText(it.Body, "", known...)
	it.Source = redactText(it.Source, "", known...)
	if len(it.Metadata) > 0 {
		// Round-trip through JSON so every value is a map, slice or
		// scalar, as it will be stored.
		var v map[string]any
		if b, err := json.Marshal(it.Metadata); err == nil && json.Unmarshal(b, &v) == nil {
			it.Metadata, _ = redactMeta(v, "", known).(map[string]any)
		}
	}
	return it
}

func redactMeta(v any, key string, known []string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[redactText(k, "", known...)] = redactMeta(val, k, known)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = redactMeta(val, key, known)
		}
		return out
	case string:
		s := redactText(x, "", known...)
		if line := key + ": " + s; key != "" && (secretAssignment.MatchString(line) || secretConfigKey.MatchString(line)) {
			return logs.Redacted
		}
		return s
	}
	return v
}

// knownValues are the secret values ingest strips from what it reads:
// at least logs.MinSecretLen bytes, without duplicates, longest first so
// a value inside another is not left half-replaced.
type knownValues []string

func newKnownValues(known []string) knownValues {
	seen := map[string]bool{}
	var k knownValues
	for _, v := range known {
		if len(v) >= logs.MinSecretLen && !seen[v] {
			seen[v] = true
			k = append(k, v)
		}
	}
	sort.SliceStable(k, func(i, j int) bool { return len(k[i]) > len(k[j]) })
	return k
}

// strip replaces every known value in b with logs.Redacted followed by
// the newlines the value held, so line numbers after it do not move. It
// returns b itself when b holds none.
func (k knownValues) strip(b []byte) []byte {
	for _, v := range k {
		if bytes.Contains(b, []byte(v)) {
			b = bytes.ReplaceAll(b, []byte(v), []byte(logs.Redacted+strings.Repeat("\n", strings.Count(v, "\n"))))
		}
	}
	return b
}

func (k knownValues) stripString(s string) string {
	for _, v := range k {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, logs.Redacted+strings.Repeat("\n", strings.Count(v, "\n")))
		}
	}
	return s
}
