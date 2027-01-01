// Package gitref holds git's ref-name rules and the push list grammar of
// steps with GitHub access (ADR 0063 §7), shared by workflow validation
// and the injection relay.
package gitref

import (
	"errors"
	"fmt"
	"strings"
)

// ValidRefName applies git check-ref-format's rules to a full ref name.
// Git and GitHub apply them too; checking here keeps a name the relay
// matched from meaning something else further on.
func ValidRefName(ref string) bool {
	if ref == "" || ref == "@" || !strings.Contains(ref, "/") ||
		strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") ||
		strings.Contains(ref, "//") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c < 0x20 || c == 0x7f || strings.IndexByte(" ~^:?*[\\", c) >= 0 {
			return false
		}
	}
	for _, part := range strings.Split(ref, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// ValidatePushPattern checks one entry of a step's push list: a branch
// name, or a branch name prefix that ends in one "*". A bare "*" would
// let the step push to every branch, the default one included.
func ValidatePushPattern(p string) error {
	if p == "" {
		return errors.New("a push entry is empty")
	}
	if p == "*" {
		return errors.New(`a push entry of only "*" would allow every branch; name the branches, such as icaro/issue-7 or icaro/*`)
	}
	if strings.HasPrefix(p, "refs/") {
		return fmt.Errorf("push entry %q: name the branch without refs/heads/", p)
	}
	name := p
	if i := strings.IndexByte(p, '*'); i >= 0 {
		if i != len(p)-1 {
			return fmt.Errorf(`push entry %q: "*" may only end an entry`, p)
		}
		// Check the prefix as part of a branch name it would match.
		name = p[:i] + "x"
	}
	if !ValidRefName("refs/heads/" + name) {
		return fmt.Errorf("push entry %q is not a valid branch name", p)
	}
	return nil
}

// PushMatches reports whether a valid push entry allows branch. An entry
// ending in "*" matches a branch with at least one more character, so
// icaro/* does not allow icaro/.
func PushMatches(pattern, branch string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(branch, prefix) && len(branch) > len(prefix)
	}
	return pattern == branch
}
