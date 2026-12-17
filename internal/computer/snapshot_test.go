package computer

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"icaro/internal/computer/cdp"
)

func TestURLs(t *testing.T) {
	for _, c := range []struct{ in, redact, clean, origin string }{
		{"https://user:pw@shop.test/a?token=abc&q=shoes&code=1&flag#access_token=xyz&x=1",
			"https://shop.test/a?token=[redacted]&q=shoes&code=[redacted]&flag#access_token=[redacted]&x=1", "https://shop.test/a", "https://shop.test"},
		{"https://shop.test/#section", "https://shop.test/#section", "https://shop.test/", "https://shop.test"},
		{"https://shop.test/?api%5Fkey=1&%zz=2&state=s&X-Amz-Signature=q&sessionid=9", "https://shop.test/?api%5Fkey=[redacted]&%zz=2&state=[redacted]&X-Amz-Signature=[redacted]&sessionid=[redacted]",
			"https://shop.test/", "https://shop.test"},
		{"%zz?token=abc#x", "%zz", "%zz", "%zz"},
		{"about:blank", "about:blank", "about:blank", "about:blank"},
		{"https://a.test:8080/x?y=1", "https://a.test:8080/x?y=1", "https://a.test:8080/x", "https://a.test:8080"},
	} {
		if got := RedactURL(c.in); got != c.redact {
			t.Errorf("RedactURL(%q) = %q, want %q", c.in, got, c.redact)
		}
		if got := CleanURL(c.in); got != c.clean {
			t.Errorf("CleanURL(%q) = %q, want %q", c.in, got, c.clean)
		}
		if got := Origin(c.in); got != c.origin {
			t.Errorf("Origin(%q) = %q, want %q", c.in, got, c.origin)
		}
	}
	for url, ok := range map[string]bool{
		"about:blank": true, "https://x.test/": true, "http://10.0.0.1:8080/a": true,
		"": false, "ftp://x.test/": false, "https:///path": false, "%zz": false, "javascript:alert(1)": false,
		"file:///etc/passwd": false, "about:config": false, "data:text/html,hi": false,
	} {
		if err := CheckURL(url); (err == nil) != ok || (err != nil && !errors.Is(err, ErrBrowserInput)) {
			t.Errorf("CheckURL(%q) = %v", url, err)
		}
	}
	// A refusal does not echo a secret back.
	if err := CheckURL("ftp://x.test/?token=abc"); err == nil || strings.Contains(err.Error(), "abc") {
		t.Errorf("refusal %v", err)
	}
}

func TestParseRef(t *testing.T) {
	for in, want := range map[string]Ref{"@3:1:42": {3, 1, 42}, "3:1:42": {3, 1, 42}, " @0:0:1 ": {0, 0, 1}} {
		if got, err := ParseRef(in); err != nil || got != want {
			t.Errorf("ParseRef(%q) = %+v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "3:1", "a:1:2", "1:b:2", "1:1:c", "-1:0:1", "1:12:1", "1:0:0", "1:0:1:2"} {
		if _, err := ParseRef(in); !errors.Is(err, ErrBrowserInput) {
			t.Errorf("ParseRef(%q): %v", in, err)
		}
	}
}

func TestChallenge(t *testing.T) {
	for url, want := range map[string]bool{
		"https://challenges.cloudflare.com/x": true, "https://newassets.hcaptcha.com/c": true, "https://www.recaptcha.net/recaptcha/api2": true,
		"https://www.google.com/recaptcha/api2/anchor": true, "https://google.com/recaptcha/x": true, "https://www.google.com/search": false,
		"https://nothcaptcha.com/": false, "about:blank": false, "%zz": false,
	} {
		if got := isChallenge(url, ""); got != want {
			t.Errorf("isChallenge(%q) = %v", url, got)
		}
	}
	for title, want := range map[string]bool{"Just a moment...": true, "Attention Required! | Cloudflare": true, "Shop": false} {
		if got := isChallenge("https://shop.test/", title); got != want {
			t.Errorf("title %q = %v", title, got)
		}
	}
}

func TestSecretKind(t *testing.T) {
	const pw, code, card = "a password field", "a one-time code field", "a payment card field"
	for _, c := range []struct {
		attrs []string
		want  string
	}{
		{[]string{"type", "PASSWORD"}, pw},
		{[]string{"name", "x", "autocomplete", "current-password"}, pw},
		{[]string{"type", "text", "name", "user_passwd"}, pw},
		{[]string{"aria-label", "Your PWD"}, pw},
		{[]string{"autocomplete", "one-time-code"}, code},
		{[]string{"autocomplete", "cc-number"}, card},
		{[]string{"name", "cardNumber"}, card},
		{[]string{"placeholder", "CVV"}, card},
		{[]string{"id", "expiry-date"}, card},
		{[]string{"name", "otp", "maxlength", "6"}, code},
		{[]string{"aria-label", "Verification code", "inputmode", "numeric"}, code},
		{[]string{"name", "pin", "type", "tel"}, code},
		{[]string{"name", "sms_code", "type", "number"}, code},
		{[]string{"name", "auth-code", "inputmode", "decimal"}, code},
		// Code-like by name but not by length, or a code that is no secret.
		{[]string{"name", "otp"}, ""},
		{[]string{"name", "otp", "maxlength", "x"}, ""},
		{[]string{"name", "zip code", "maxlength", "5"}, ""},
		{[]string{"placeholder", "Promo code", "maxlength", "8"}, ""},
		{[]string{"type", "text", "autocomplete", "email"}, ""},
		{[]string{"type"}, ""},
		{nil, ""},
	} {
		if got := secretKind(c.attrs); got != c.want {
			t.Errorf("secretKind(%v) = %q, want %q", c.attrs, got, c.want)
		}
	}
}

func TestSnapshotText(t *testing.T) {
	long := strings.Repeat("é", maxNameChars+5)
	if got := oneLine("  a \n\t b  "); got != "a b" {
		t.Errorf("oneLine %q", got)
	}
	if got := oneLine(long); got != strings.Repeat("é", maxNameChars)+"…" {
		t.Errorf("oneLine long %q", got)
	}
	raw := func(s string) *axValue { return &axValue{Value: json.RawMessage(s)} }
	for v, want := range map[*axValue]string{nil: "", {}: "", raw(`"x"`): "x", raw(`3.5`): "3.5", raw(`true`): "true", raw(`{"a":1}`): "", raw(`null`): ""} {
		if got := v.text(); got != want {
			t.Errorf("text(%v) = %q, want %q", v, got, want)
		}
	}

	// Candidates: shown roles with a DOM node, in document order, with
	// their properties; text repeating its element's name is left out.
	mixed := node("4", "1", "checkbox", "All", 4)
	mixed.Properties = []axProperty{{Name: "checked", Value: axValue{Value: json.RawMessage(`"mixed"`)}}, prop("required", true), prop("expanded", false)}
	nodes := []axNode{
		node("1", "", "RootWebArea", "Root", 1, "2", "4", "5", "6", "missing"),
		node("2", "1", "button", "Save draft", 2, "3"),
		node("3", "2", "StaticText", "Save", 3),
		mixed,
		node("5", "1", "generic", "Wrapper", 5, "7"),
		node("6", "1", "button", "No node", 0),
		node("7", "5", "StaticText", "Inside", 7),
	}
	got := candidates(2, frameNodes{Nodes: nodes})
	var lines []string
	for _, e := range got {
		lines = append(lines, strings.TrimSuffix(elementLine(4, e), "\n"))
	}
	want := []string{`@4:2:2 button "Save draft"`, `@4:2:4 checkbox "All" checked=mixed required`, `@4:2:7 text "Inside"`}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("candidates %q", lines)
	}

	// The caps: elements, then characters; a dialog and a challenge.
	var elems []element
	for i := range maxSnapshotElements + 50 {
		elems = append(elems, element{backend: int64(i + 1), role: "link", name: "n", inView: i%2 == 1})
	}
	text := formatSnapshot(page{URL: "https://x.test/?sig=1", Title: "T", Rev: 2, Dialog: `alert "hi"`, Challenge: true, FramesLeft: 2}, elems)
	if !strings.HasPrefix(text, "page https://x.test/?sig=[redacted]  \"T\"   rev 2\n@2:0:2 link \"n\"\n") ||
		!strings.Contains(text, "(50 more elements not shown;") || !strings.Contains(text, "(2 frames not shown)") ||
		!strings.HasSuffix(text, "dialog: alert \"hi\"   challenge: needs-person (never solve it: ask a person with browser_handoff)\n") {
		t.Fatalf("snapshot:\n%s", text)
	}
	if n := strings.Count(text, "\n@"); n != maxSnapshotElements {
		t.Fatalf("%d elements shown", n)
	}
	elems = elems[:0]
	for i := range 150 {
		elems = append(elems, element{backend: int64(i + 1), role: "text", name: long})
	}
	text = formatSnapshot(page{URL: "about:blank"}, elems)
	if len(text) > maxSnapshotChars+200 || !strings.Contains(text, "more elements not shown") {
		t.Fatalf("character cap: %d bytes", len(text))
	}
}

func TestNavigationChecks(t *testing.T) {
	if !(box{0, 0, 10, 10}).meets(100, 100) || (box{0, 200, 10, 210}).meets(100, 100) || (box{5, 5, 5, 9}).meets(100, 100) {
		t.Fatal("meets")
	}
	for ev, want := range map[*cdp.Event]bool{
		{Method: "Page.frameNavigated", Params: json.RawMessage(`{"frame":{"id":"a"}}`)}:                true,
		{Method: "Page.frameNavigated", Params: json.RawMessage(`{"frame":{"id":"a","parentId":"b"}}`)}: false,
		{Method: "Page.frameNavigated", Params: json.RawMessage(`{"frame":1}`)}:                         false,
		{Method: "Page.navigatedWithinDocument"}:                                                        true,
		{Method: "Page.loadEventFired"}:                                                                 false,
	} {
		if got := isNavigation(*ev); got != want {
			t.Errorf("isNavigation(%s %s) = %v", ev.Method, ev.Params, got)
		}
	}
}
