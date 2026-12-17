package computer

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Snapshot caps (ADR 0054).
const (
	maxSnapshotElements = 200
	maxSnapshotChars    = 20000
	maxSnapshotFrames   = 12
	maxNameChars        = 200
)

// axValue is an accessibility value; only strings and numbers are shown.
type axValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (v *axValue) text() string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(v.Value, &n) == nil {
		return n.String()
	}
	var b bool
	if json.Unmarshal(v.Value, &b) == nil {
		return strconv.FormatBool(b)
	}
	return ""
}

type axProperty struct {
	Name  string  `json:"name"`
	Value axValue `json:"value"`
}

// axNode is a node of Accessibility.getFullAXTree.
type axNode struct {
	NodeID     string       `json:"nodeId"`
	Ignored    bool         `json:"ignored"`
	Role       *axValue     `json:"role"`
	Name       *axValue     `json:"name"`
	Value      *axValue     `json:"value"`
	Properties []axProperty `json:"properties"`
	ParentID   string       `json:"parentId"`
	ChildIDs   []string     `json:"childIds"`
	BackendID  int64        `json:"backendDOMNodeId"`
}

// shownRoles are the roles a snapshot lists, each with a reference.
var shownRoles = map[string]bool{
	// Interactive.
	"button": true, "link": true, "textbox": true, "searchbox": true, "combobox": true, "listbox": true, "option": true,
	"checkbox": true, "radio": true, "switch": true, "slider": true, "spinbutton": true, "menuitem": true,
	"menuitemcheckbox": true, "menuitemradio": true, "tab": true, "treeitem": true, "textarea": true,
	// Structure people read.
	"heading": true, "img": true, "image": true, "cell": true, "gridcell": true, "columnheader": true, "rowheader": true,
	"dialog": true, "alertdialog": true, "alert": true, "status": true, "StaticText": true, "listitem": true,
}

// shownProps are the properties a line carries, with how they print.
var shownProps = []string{"disabled", "checked", "pressed", "selected", "expanded", "required", "invalid", "readonly", "level", "focused"}

// frameNodes is one frame document's accessibility tree.
type frameNodes struct {
	Nodes []axNode
}

// element is one line of a snapshot.
type element struct {
	frame   int
	backend int64
	role    string
	name    string
	value   string
	props   []string
	inView  bool
}

// candidates lists a frame's shown elements in document order. A text
// node that repeats the name of the element it sits in is left out.
func candidates(frame int, f frameNodes) []element {
	byID := make(map[string]*axNode, len(f.Nodes))
	for i := range f.Nodes {
		byID[f.Nodes[i].NodeID] = &f.Nodes[i]
	}
	var out []element
	var walk func(id, shownName string, depth int)
	walk = func(id, shownName string, depth int) {
		n := byID[id]
		if n == nil || depth > 512 {
			return
		}
		role, name := n.Role.text(), oneLine(n.Name.text())
		repeated := role == "StaticText" && (name == "" || strings.Contains(shownName, name))
		if !n.Ignored && shownRoles[role] && n.BackendID > 0 && !repeated {
			e := element{frame: frame, backend: n.BackendID, role: role, name: name, value: oneLine(n.Value.text())}
			if role == "StaticText" {
				e.role = "text"
			}
			for _, p := range shownProps {
				for _, q := range n.Properties {
					if q.Name != p {
						continue
					}
					switch v := q.Value.text(); {
					case p == "level":
						e.props = append(e.props, "level="+v)
					case v == "true" || v == "mixed":
						if v == "mixed" {
							e.props = append(e.props, p+"=mixed")
						} else {
							e.props = append(e.props, p)
						}
					}
				}
			}
			out = append(out, e)
			if name != "" {
				shownName = name
			}
		}
		for _, c := range n.ChildIDs {
			walk(c, shownName, depth+1)
		}
	}
	for i := range f.Nodes {
		if f.Nodes[i].ParentID == "" {
			walk(f.Nodes[i].NodeID, "", 0)
		}
	}
	return out
}

// oneLine trims text to one line of at most maxNameChars.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxNameChars {
		s = string(r[:maxNameChars]) + "…"
	}
	return s
}

// page is what a snapshot says about the page beside its elements.
type page struct {
	URL, Title string
	Rev        int
	Dialog     string // "" for none
	Chooser    string // an open file chooser; "" for none
	Challenge  bool
	// FramesLeft counts frame documents not shown (over the cap, or out
	// of reach).
	FramesLeft int
}

// formatSnapshot writes a snapshot (ADR 0054): a header, the elements in
// the viewport first, within the caps, and a footer.
func formatSnapshot(p page, elems []element) string {
	var b strings.Builder
	fmt.Fprintf(&b, "page %s  %s   rev %d\n", RedactURL(p.URL), strconv.Quote(oneLine(p.Title)), p.Rev)
	ordered := make([]element, 0, len(elems))
	for _, e := range elems {
		if e.inView {
			ordered = append(ordered, e)
		}
	}
	for _, e := range elems {
		if !e.inView {
			ordered = append(ordered, e)
		}
	}
	shown := 0
	for _, e := range ordered {
		line := elementLine(p.Rev, e)
		if shown == maxSnapshotElements || b.Len()+len(line) > maxSnapshotChars {
			break
		}
		b.WriteString(line)
		shown++
	}
	if left := len(ordered) - shown; left > 0 {
		fmt.Fprintf(&b, "(%d more elements not shown; scroll, or wait for the page, then snapshot again)\n", left)
	}
	if p.FramesLeft > 0 {
		fmt.Fprintf(&b, "(%d frames not shown)\n", p.FramesLeft)
	}
	dialog, challenge := "none", "none"
	if p.Dialog != "" {
		dialog = p.Dialog
	}
	if p.Challenge {
		challenge = "needs-person (never solve it: ask a person with browser_handoff)"
	}
	fmt.Fprintf(&b, "dialog: %s   challenge: %s", dialog, challenge)
	if p.Chooser != "" {
		b.WriteString("   file chooser: " + p.Chooser)
	}
	b.WriteByte('\n')
	return b.String()
}

func elementLine(rev int, e element) string {
	var b strings.Builder
	fmt.Fprintf(&b, "@%d:%d:%d %s", rev, e.frame, e.backend, e.role)
	if e.name != "" {
		b.WriteString(" " + strconv.Quote(e.name))
	}
	if e.value != "" {
		b.WriteString(" value=" + strconv.Quote(e.value))
	}
	for _, p := range e.props {
		b.WriteString(" " + p)
	}
	b.WriteByte('\n')
	return b.String()
}

// Ref is a parsed element reference, revision:frame:backendNodeId.
type Ref struct {
	Rev, Frame int
	Backend    int64
}

// ParseRef reads a reference as snapshots print it, with or without "@".
func ParseRef(s string) (Ref, error) {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "@"), ":")
	if len(parts) != 3 {
		return Ref{}, fmt.Errorf("%w: reference %q is not revision:frame:node, as a snapshot prints it", ErrBrowserInput, s)
	}
	rev, err1 := strconv.Atoi(parts[0])
	frame, err2 := strconv.Atoi(parts[1])
	backend, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || rev < 0 || frame < 0 || frame >= maxSnapshotFrames || backend <= 0 {
		return Ref{}, fmt.Errorf("%w: reference %q is not revision:frame:node, as a snapshot prints it", ErrBrowserInput, s)
	}
	return Ref{Rev: rev, Frame: frame, Backend: backend}, nil
}

// challengeHosts are the hosts of challenge (CAPTCHA) widgets and
// interstitials: a frame from one means a person is needed.
var challengeHosts = []string{
	"challenges.cloudflare.com", "hcaptcha.com", "recaptcha.net", "arkoselabs.com", "funcaptcha.com",
	"captcha-delivery.com", "px-cdn.net", "perimeterx.net", "geetest.com",
}

// isChallenge reports whether a frame URL or the page title shows a
// challenge.
func isChallenge(frameURL, title string) bool {
	host := ""
	if o := Origin(frameURL); strings.Contains(o, "://") {
		host = strings.ToLower(o[strings.Index(o, "://")+3:])
	}
	for _, h := range challengeHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	if (host == "www.google.com" || host == "google.com") && strings.Contains(frameURL, "/recaptcha/") {
		return true
	}
	t := strings.ToLower(title)
	return strings.HasPrefix(t, "just a moment") || strings.Contains(t, "attention required! | cloudflare")
}
