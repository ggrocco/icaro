package gitref

import "testing"

func TestValidRefName(t *testing.T) {
	for ref, want := range map[string]bool{
		"refs/heads/main": true, "refs/heads/icaro/issue-7": true, "": false, "@": false, "main": false,
		"/refs/heads/x": false, "refs/heads/x/": false, "refs/heads/x.": false, "refs//x": false,
		"refs/heads/a..b": false, "refs/heads/a@{b": false, "refs/heads/a b": false, "refs/heads/a\x01": false,
		"refs/heads/a\x7f": false, "refs/heads/a~1": false, "refs/heads/.hidden": false, "refs/heads/x.lock": false,
		"refs/heads/a*": false,
	} {
		if got := ValidRefName(ref); got != want {
			t.Errorf("%q: %v", ref, got)
		}
	}
}

func TestValidatePushPattern(t *testing.T) {
	for p, ok := range map[string]bool{
		"icaro/issue-7": true, "icaro/*": true, "feature-*": true, "": false, "*": false,
		"refs/heads/x": false, "a*b": false, "a**": false, "bad..name": false, ".x*": false,
	} {
		if err := ValidatePushPattern(p); (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
}

func TestPushMatches(t *testing.T) {
	for _, c := range []struct {
		p, b string
		want bool
	}{
		{"icaro/issue-7", "icaro/issue-7", true}, {"icaro/issue-7", "icaro/issue-70", false},
		{"icaro/*", "icaro/x", true}, {"icaro/*", "icaro/", false}, {"icaro/*", "main", false},
	} {
		if got := PushMatches(c.p, c.b); got != c.want {
			t.Errorf("%v: %v", c, got)
		}
	}
}
