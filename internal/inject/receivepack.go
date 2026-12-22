package inject

// The push limit of agent steps (ADR 0063 §7). A step that may push names
// the branches it may update; the relay reads each git-receive-pack
// request up to the end of its command list, before any pack data, and
// refuses the whole push when one command is outside that list, deletes a
// ref or touches a tag. The pack of a refused push is never forwarded.
//
// The request body is untrusted: it comes from whatever the agent ran.
// ReadReceivePack bounds what it reads and keeps the exact bytes, so the
// relay forwards the commands it checked, not a second reading of them.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxReceivePackHead bounds the bytes read before the pack: the
	// command list, its capabilities and any shallow lines.
	maxReceivePackHead = 1 << 20
	// maxPushCommands bounds the ref updates one push may ask for.
	maxPushCommands = 1000
	// maxPktLine is git's largest pkt-line, length prefix included.
	maxPktLine = 65520

	// ReceivePackResultType is the content type of a receive-pack reply.
	ReceivePackResultType = "application/x-git-receive-pack-result"
)

// ErrMalformedPush is returned for a receive-pack request the relay
// cannot read as git writes it. The push is refused.
var ErrMalformedPush = errors.New("malformed git push")

// RefCommand is one ref update of a push: the ref's old and new object
// ids, as hex, and its full name.
type RefCommand struct {
	Old, New, Ref string
}

// Delete reports whether the command deletes the ref.
func (c RefCommand) Delete() bool { return zeroOID(c.New) }

// ReceivePack is the head of a git-receive-pack request: everything
// before the pack.
type ReceivePack struct {
	Commands []RefCommand
	// Capabilities are those the client asked for on its first command.
	Capabilities []string
	// Head holds the bytes read, exactly as received, for the relay to
	// forward ahead of the rest of the body.
	Head []byte
}

// Has reports whether the client asked for a capability.
func (p *ReceivePack) Has(capability string) bool {
	for _, c := range p.Capabilities {
		if c == capability || strings.HasPrefix(c, capability+"=") {
			return true
		}
	}
	return false
}

// CheckReceivePackEncoding refuses a compressed request body. The relay
// checks the commands it reads; GitHub would decompress the body and act
// on commands the relay never saw.
func CheckReceivePackEncoding(h http.Header) error {
	for _, v := range h.Values("Content-Encoding") {
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" && !strings.EqualFold(e, "identity") {
				return fmt.Errorf("%w: content encoding %q", ErrMalformedPush, e)
			}
		}
	}
	return nil
}

// ReadReceivePack reads a git-receive-pack request body up to the flush
// packet that ends its command list, and no further: the pack, and any
// push options before it, stay unread in r. A body that is only a flush
// packet is git's probe before a large push: it has no commands.
func ReadReceivePack(r io.Reader) (*ReceivePack, error) {
	var head bytes.Buffer
	lim := &io.LimitedReader{R: r, N: maxReceivePackHead}
	tee := io.TeeReader(lim, &head)
	p := &ReceivePack{}
	first := true
	for {
		line, flush, err := readPktLine(tee)
		if err != nil {
			if lim.N <= 0 {
				return nil, fmt.Errorf("%w: more than %d bytes before the pack", ErrMalformedPush, maxReceivePackHead)
			}
			return nil, err
		}
		if flush {
			break
		}
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "shallow ") {
			// A push from a shallow clone names its shallow commits first.
			if len(p.Commands) > 0 || !validOID(strings.TrimPrefix(line, "shallow ")) {
				return nil, fmt.Errorf("%w: shallow line %q", ErrMalformedPush, cut(line, 80))
			}
			continue
		}
		if first && strings.HasPrefix(line, "push-cert") {
			return nil, fmt.Errorf("%w: signed pushes are not supported", ErrMalformedPush)
		}
		if first {
			if cmd, caps, ok := strings.Cut(line, "\x00"); ok {
				line = cmd
				p.Capabilities = strings.Fields(caps)
			}
			first = false
		}
		c, err := parseRefCommand(line)
		if err != nil {
			return nil, err
		}
		if len(p.Commands) == maxPushCommands {
			return nil, fmt.Errorf("%w: more than %d ref updates", ErrMalformedPush, maxPushCommands)
		}
		p.Commands = append(p.Commands, c)
	}
	if len(p.Commands) == 0 {
		// Before a large push, git probes the server with a lone flush
		// packet; it updates nothing. No pack follows an empty command
		// list, so anything after one is refused.
		var b [1]byte
		if n, _ := io.ReadFull(r, b[:]); n > 0 {
			return nil, fmt.Errorf("%w: data after an empty command list", ErrMalformedPush)
		}
	}
	p.Head = head.Bytes()
	return p, nil
}

// readPktLine reads one pkt-line. A flush packet (0000) returns flush;
// the delimiter and response-end packets of protocol v2 have no place in
// a push and are malformed.
func readPktLine(r io.Reader) (line string, flush bool, err error) {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return "", false, fmt.Errorf("%w: truncated before the end of the command list", ErrMalformedPush)
	}
	size, err := strconv.ParseUint(string(n[:]), 16, 16)
	if err != nil {
		return "", false, fmt.Errorf("%w: bad pkt-line length %q", ErrMalformedPush, n[:])
	}
	switch {
	case size == 0:
		return "", true, nil
	case size < 4 || size > maxPktLine:
		return "", false, fmt.Errorf("%w: pkt-line length %d", ErrMalformedPush, size)
	}
	buf := make([]byte, size-4)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", false, fmt.Errorf("%w: truncated pkt-line", ErrMalformedPush)
	}
	return string(buf), false, nil
}

// parseRefCommand reads "<old-oid> <new-oid> <ref>".
func parseRefCommand(line string) (RefCommand, error) {
	f := strings.SplitN(line, " ", 3)
	if len(f) != 3 || !validOID(f[0]) || !validOID(f[1]) || len(f[0]) != len(f[1]) || f[2] == "" {
		return RefCommand{}, fmt.Errorf("%w: ref update %q", ErrMalformedPush, cut(line, 120))
	}
	return RefCommand{Old: f[0], New: f[1], Ref: f[2]}, nil
}

// validOID accepts a SHA-1 or SHA-256 object id in lowercase hex.
func validOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func zeroOID(s string) bool { return strings.Trim(s, "0") == "" }

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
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
	if !validRefName("refs/heads/" + name) {
		return fmt.Errorf("push entry %q is not a valid branch name", p)
	}
	return nil
}

// PushPolicy holds the branches one step may push to.
type PushPolicy struct {
	exact    map[string]bool
	prefixes []string
}

// NewPushPolicy builds a policy from a step's rendered push list.
func NewPushPolicy(patterns []string) (*PushPolicy, error) {
	if len(patterns) == 0 {
		return nil, errors.New("a push list is empty")
	}
	p := &PushPolicy{exact: map[string]bool{}}
	for _, pat := range patterns {
		if err := ValidatePushPattern(pat); err != nil {
			return nil, err
		}
		if prefix, ok := strings.CutSuffix(pat, "*"); ok {
			p.prefixes = append(p.prefixes, prefix)
		} else {
			p.exact[pat] = true
		}
	}
	sort.Strings(p.prefixes)
	return p, nil
}

// Refusal is why one ref update of a push was refused.
type Refusal struct {
	Ref, Reason string
}

// Check returns a refusal for each command the policy does not allow; an
// empty result allows the push. One refusal refuses the whole push.
func (p *PushPolicy) Check(cmds []RefCommand) []Refusal {
	var out []Refusal
	for _, c := range cmds {
		if r := p.reason(c); r != "" {
			out = append(out, Refusal{Ref: c.Ref, Reason: r})
		}
	}
	return out
}

func (p *PushPolicy) reason(c RefCommand) string {
	switch {
	case !validRefName(c.Ref):
		return "invalid ref name"
	case strings.HasPrefix(c.Ref, "refs/tags/"):
		return "this step may not push tags"
	case !strings.HasPrefix(c.Ref, "refs/heads/"):
		return "this step may push only branches"
	case c.Delete():
		return "this step may not delete branches"
	}
	if branch := strings.TrimPrefix(c.Ref, "refs/heads/"); !p.allows(branch) {
		return "branch " + branch + " is not in this step's push list"
	}
	return ""
}

func (p *PushPolicy) allows(branch string) bool {
	if p.exact[branch] {
		return true
	}
	for _, pre := range p.prefixes {
		if strings.HasPrefix(branch, pre) && len(branch) > len(pre) {
			return true
		}
	}
	return false
}

// validRefName applies git check-ref-format's rules to a full ref name.
// Git and GitHub apply them too; checking here keeps a name the policy
// matched from meaning something else further on.
func validRefName(ref string) bool {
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

// RefusalReport is the receive-pack reply that refuses a push: every
// command fails, the refused ones with their reason and the others
// because the push is refused whole. git push prints each as
// "! [remote rejected] <ref> (<reason>)".
func RefusalReport(p *ReceivePack, refusals []Refusal) []byte {
	why := map[string]string{}
	for _, r := range refusals {
		why[r.Ref] = r.Reason
	}
	var status bytes.Buffer
	status.Write(pktLine("unpack ok\n"))
	for _, c := range p.Commands {
		reason := why[c.Ref]
		if reason == "" {
			reason = "push refused: another ref in it is not allowed"
		}
		status.Write(pktLine("ng " + c.Ref + " " + reason + "\n"))
	}
	status.WriteString("0000")
	if !p.Has("report-status") && !p.Has("report-status-v2") {
		return nil
	}
	if !p.Has("side-band-64k") && !p.Has("side-band") {
		return status.Bytes()
	}
	// With side-band, the report travels in band 1, and band 2 carries a
	// message git shows as "remote: ...".
	max := 999
	if p.Has("side-band-64k") {
		max = maxPktLine - 5
	}
	var out bytes.Buffer
	out.Write(pktLine("\x02Icaro refused this push: a step may push only to the branches in its push list.\n"))
	// An index that always moves forward, so the loop ends whatever its
	// condition says (a mutation of it must not loop for ever).
	b := status.Bytes()
	for i := 0; i < len(b); i += max {
		out.Write(pktLine("\x01" + string(b[i:min(i+max, len(b))])))
	}
	out.WriteString("0000")
	return out.Bytes()
}

// pktLine frames s as one pkt-line.
func pktLine(s string) []byte {
	return []byte(fmt.Sprintf("%04x%s", len(s)+4, s))
}
