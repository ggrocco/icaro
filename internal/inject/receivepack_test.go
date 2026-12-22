package inject

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/cgi" //nolint:gosec // test-only smart-HTTP git remote; Go >= 1.6.3 is not vulnerable to httpoxy
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	oidA = "1111111111111111111111111111111111111111"
	oidB = "2222222222222222222222222222222222222222"
	zero = "0000000000000000000000000000000000000000"
)

// pushBody frames ref commands as git writes a receive-pack request.
func pushBody(caps string, cmds ...string) string {
	var b strings.Builder
	for i, c := range cmds {
		if i == 0 && caps != "" {
			c += "\x00" + caps
		}
		b.Write(pktLine(c + "\n"))
	}
	b.WriteString("0000")
	return b.String()
}

func TestReadReceivePack(t *testing.T) {
	body := pushBody("report-status side-band-64k agent=git/2.43.0",
		oidA+" "+oidB+" refs/heads/icaro/issue-7", zero+" "+oidB+" refs/heads/icaro/issue-8")
	r := strings.NewReader(body + "PACKDATA")
	p, err := ReadReceivePack(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Commands) != 2 || p.Commands[1] != (RefCommand{Old: zero, New: oidB, Ref: "refs/heads/icaro/issue-8"}) {
		t.Fatalf("%+v", p.Commands)
	}
	if !p.Has("report-status") || !p.Has("agent") || p.Has("atomic") {
		t.Fatalf("%v", p.Capabilities)
	}
	// The head is exactly what was read, and the pack is left unread.
	if string(p.Head) != body {
		t.Fatalf("head %q", p.Head)
	}
	if rest, _ := io.ReadAll(r); string(rest) != "PACKDATA" {
		t.Fatalf("rest %q", rest)
	}
	// Shallow lines come first; a SHA-256 push works the same.
	sha256 := strings.Repeat("a", 64)
	p, err = ReadReceivePack(strings.NewReader(string(pktLine("shallow "+oidA+"\n")) + pushBody("", sha256+" "+strings.Repeat("b", 64)+" refs/heads/x")))
	if err != nil || len(p.Commands) != 1 || p.Capabilities != nil {
		t.Fatalf("%+v %v", p, err)
	}
	// The longest pkt-line git writes is read; one byte more is not.
	ref := "refs/heads/" + strings.Repeat("a", maxPktLine-4-len(oidA+" "+oidB+" refs/heads/")-1)
	longest := oidA + " " + oidB + " " + ref + "\n"
	if p, err := ReadReceivePack(strings.NewReader(string(pktLine(longest)) + "0000")); err != nil || p.Commands[0].Ref != ref {
		t.Fatalf("a %d-byte pkt-line: %v", len(longest)+4, err)
	}
	if _, err := ReadReceivePack(strings.NewReader(string(pktLine(longest+"a")) + "0000")); !errors.Is(err, ErrMalformedPush) {
		t.Fatalf("a %d-byte pkt-line: %v", len(longest)+5, err)
	}
	// git's probe before a large push: a lone flush, no commands.
	p, err = ReadReceivePack(strings.NewReader("0000"))
	if err != nil || len(p.Commands) != 0 || string(p.Head) != "0000" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestReadReceivePackRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"empty":            "",
		"probe and data":   "0000PACK",
		"truncated length": "00",
		"bad length":       "zzzz",
		"short length":     "0003",
		"delimiter":        "0001",
		"too long":         "fff1" + strings.Repeat("a", 10),
		"truncated line":   "0010abc",
		"no flush":         string(pktLine(oidA + " " + oidB + " refs/heads/x\n")),
		"bad oid":          pushBody("", "xyz "+oidB+" refs/heads/x"),
		"uppercase oid":    pushBody("", strings.Repeat("A", 40)+" "+oidB+" refs/heads/x"),
		"mixed oid sizes":  pushBody("", oidA+" "+strings.Repeat("b", 64)+" refs/heads/x"),
		"no ref":           pushBody("", oidA+" "+oidB+" "),
		"two fields":       pushBody("", oidA+" "+oidB),
		"signed push":      pushBody("", "push-cert\x00report-status"),
		"shallow late":     pushBody("", oidA+" "+oidB+" refs/heads/x", "shallow "+oidA),
		"bad shallow":      pushBody("", "shallow nope", oidA+" "+oidB+" refs/heads/x"),
		"long bad line":    pushBody("", "x"+strings.Repeat(" y", 200)),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadReceivePack(strings.NewReader(body)); !errors.Is(err, ErrMalformedPush) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("too many commands", func(t *testing.T) {
		cmds := make([]string, maxPushCommands+1)
		for i := range cmds {
			cmds[i] = oidA + " " + oidB + " refs/heads/b"
		}
		if _, err := ReadReceivePack(strings.NewReader(pushBody("", cmds...))); err == nil || !strings.Contains(err.Error(), "ref updates") {
			t.Fatal(err)
		}
	})
	t.Run("head too big", func(t *testing.T) {
		line := string(pktLine("shallow " + oidA + "\n"))
		body := strings.Repeat(line, maxReceivePackHead/len(line)+1)
		if _, err := ReadReceivePack(strings.NewReader(body)); err == nil || !strings.Contains(err.Error(), "before the pack") {
			t.Fatal(err)
		}
	})
}

func TestCheckReceivePackEncoding(t *testing.T) {
	for _, ok := range []string{"", "identity", " Identity "} {
		h := http.Header{}
		if ok != "" {
			h.Set("Content-Encoding", ok)
		}
		if err := CheckReceivePackEncoding(h); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"gzip", "identity, gzip", "br"} {
		h := http.Header{"Content-Encoding": {bad}}
		if err := CheckReceivePackEncoding(h); !errors.Is(err, ErrMalformedPush) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestValidatePushPattern(t *testing.T) {
	for _, ok := range []string{"icaro/issue-7", "icaro/*", "icaro/issue-*", "feature", "a*"} {
		if err := ValidatePushPattern(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for bad, want := range map[string]string{
		"":              "empty",
		"*":             "every branch",
		"refs/heads/x":  "without refs/heads/",
		"icaro/*/x":     "may only end",
		"a**":           "may only end",
		"*a":            "may only end",
		"bad..name":     "not a valid branch name",
		"x.lock":        "not a valid branch name",
		"with space":    "not a valid branch name",
		"/lead":         "not a valid branch name",
		"trail/":        "not a valid branch name",
		"icaro/.hidden": "not a valid branch name",
		"a@{b":          "not a valid branch name",
		"x~1":           "not a valid branch name",
		"end.":          "not a valid branch name",
	} {
		if err := ValidatePushPattern(bad); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", bad, err, want)
		}
	}
	if _, err := NewPushPolicy(nil); err == nil {
		t.Error("an empty push list")
	}
	if _, err := NewPushPolicy([]string{"ok", "*"}); err == nil {
		t.Error("a bad entry")
	}
}

func TestPushPolicyCheck(t *testing.T) {
	p, err := NewPushPolicy([]string{"icaro/issue-7", "icaro/tmp-*"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := func(old, new, ref string) RefCommand { return RefCommand{Old: old, New: new, Ref: ref} }
	for ref, want := range map[RefCommand]string{
		cmd(oidA, oidB, "refs/heads/icaro/issue-7"):   "",
		cmd(zero, oidB, "refs/heads/icaro/issue-7"):   "",
		cmd(oidA, oidB, "refs/heads/icaro/tmp-a/b"):   "",
		cmd(oidA, oidB, "refs/heads/icaro/tmp-"):      "not in this step's push list",
		cmd(oidA, oidB, "refs/heads/icaro/issue-70"):  "not in this step's push list",
		cmd(oidA, oidB, "refs/heads/main"):            "not in this step's push list",
		cmd(oidA, zero, "refs/heads/icaro/issue-7"):   "may not delete",
		cmd(zero, oidB, "refs/tags/v1"):               "may not push tags",
		cmd(oidA, oidB, "refs/notes/commits"):         "only branches",
		cmd(oidA, oidB, "refs/pull/1/head"):           "only branches",
		cmd(oidA, oidB, "HEAD"):                       "invalid ref name",
		cmd(oidA, oidB, "refs/heads/icaro/tmp-../x"):  "invalid ref name",
		cmd(oidA, oidB, "refs/heads/icaro/issue-7\n"): "invalid ref name",
	} {
		got := p.Check([]RefCommand{ref})
		switch {
		case want == "" && len(got) != 0:
			t.Errorf("%s: refused %+v", ref.Ref, got)
		case want != "" && (len(got) != 1 || !strings.Contains(got[0].Reason, want)):
			t.Errorf("%q: %+v, want %q", ref.Ref, got, want)
		}
	}
}

func TestRefusalReport(t *testing.T) {
	cmds := []string{oidA + " " + oidB + " refs/heads/icaro/issue-7", oidA + " " + oidB + " refs/heads/main"}
	refusals := []Refusal{{Ref: "refs/heads/main", Reason: "branch main is not in this step's push list"}}
	plain, _ := ReadReceivePack(strings.NewReader(pushBody("report-status", cmds...)))
	want := string(pktLine("unpack ok\n")) +
		string(pktLine("ng refs/heads/icaro/issue-7 push refused: another ref in it is not allowed\n")) +
		string(pktLine("ng refs/heads/main branch main is not in this step's push list\n")) + "0000"
	if got := string(RefusalReport(plain, refusals)); got != want {
		t.Fatalf("%q", got)
	}
	// No report-status: the client reads no report.
	none, _ := ReadReceivePack(strings.NewReader(pushBody("agent=x", cmds...)))
	if got := RefusalReport(none, refusals); got != nil {
		t.Fatalf("%q", got)
	}
	// side-band: a message in band 2, the report in band 1. A small band
	// splits the report into several packets.
	for caps, packets := range map[string]int{"report-status side-band-64k": 1, "report-status-v2 side-band": 1} {
		p, _ := ReadReceivePack(strings.NewReader(pushBody(caps, cmds...)))
		got := RefusalReport(p, refusals)
		r := bytes.NewReader(got)
		msg, _, _ := readPktLine(r)
		if !strings.HasPrefix(msg, "\x02Icaro refused this push") {
			t.Fatalf("%s: %q", caps, msg)
		}
		var report strings.Builder
		n := 0
		for {
			line, flush, err := readPktLine(r)
			if err != nil {
				t.Fatal(err)
			}
			if flush {
				break
			}
			if line[0] != '\x01' || len(line) == 1 {
				t.Fatalf("band %d, %d bytes", line[0], len(line))
			}
			report.WriteString(line[1:])
			n++
		}
		if report.String() != want || n < packets {
			t.Fatalf("%s: %q in %d packets", caps, report.String(), n)
		}
	}
	long := make([]string, 40)
	for i := range long {
		long[i] = oidA + " " + oidB + " refs/heads/main"
	}
	p, _ := ReadReceivePack(strings.NewReader(pushBody("report-status side-band", long...)))
	if got := RefusalReport(p, refusals); bytes.Count(got, []byte("\x01")) < 2 {
		t.Fatalf("a long report fits one side-band packet of 999 bytes: %d", len(got))
	}
	// The largest report, side-band-64k: every packet stays within git's
	// pkt-line limit, and the report needs more than one.
	most := make([]string, maxPushCommands)
	for i := range most {
		most[i] = oidA + " " + oidB + " refs/heads/main"
	}
	p, _ = ReadReceivePack(strings.NewReader(pushBody("report-status side-band-64k", most...)))
	r := bytes.NewReader(RefusalReport(p, refusals))
	packets := 0
	for {
		line, flush, err := readPktLine(r)
		if err != nil {
			t.Fatalf("packet %d: %v", packets, err)
		}
		if flush {
			break
		}
		if len(line) < 2 {
			t.Fatalf("packet %d is empty", packets)
		}
		packets++
	}
	if packets < 3 { // the message and at least two report packets
		t.Fatalf("%d packets", packets)
	}
}

// relayRemote serves a bare repository through git http-backend behind a
// handler that does what the relay does with a step's push list: read
// the commands, refuse the push or forward it whole.
func relayRemote(t *testing.T, push []string) (url, bare string, refused *[]Refusal) {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	bare = filepath.Join(root, "remote.git")
	run(t, root, "init", "-q", "--bare", bare)
	run(t, bare, "config", "http.receivepack", "true")
	policy, err := NewPushPolicy(push)
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	var seen []Refusal
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			backend.ServeHTTP(w, r)
			return
		}
		if err := CheckReceivePackEncoding(r.Header); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p, err := ReadReceivePack(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if refusals := policy.Check(p.Commands); len(refusals) > 0 {
			seen = append(seen, refusals...)
			w.Header().Set("Content-Type", ReceivePackResultType)
			_, _ = w.Write(RefusalReport(p, refusals))
			return
		}
		body := io.MultiReader(bytes.NewReader(p.Head), r.Body)
		if r.ContentLength < 0 {
			// net/http/cgi cannot pass a chunked body on to git
			// http-backend, so the test buffers it; the relay streams.
			b, err := io.ReadAll(body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body, r.ContentLength, r.TransferEncoding = bytes.NewReader(b), int64(len(b)), nil
		}
		r.Body = io.NopCloser(body)
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/remote.git", bare, &seen
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCmd(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func gitCmd(dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "git", args...) //nolint:gosec // test-only git with the test's own arguments
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// The push limit against a real git client: the branch in the list is
// pushed, and main, a tag, a deletion and a push mixing an allowed ref
// with another are refused whole, with git's own report.
func TestPushLimitWithGit(t *testing.T) {
	url, bare, refused := relayRemote(t, []string{"icaro/issue-7"})
	work := t.TempDir()
	run(t, work, "init", "-q", "-b", "main")
	run(t, work, "commit", "-q", "--allow-empty", "-m", "one")
	run(t, work, "remote", "add", "origin", url)

	run(t, work, "push", "-q", "origin", "HEAD:refs/heads/icaro/issue-7")
	head := run(t, work, "rev-parse", "HEAD")
	if got, _ := gitCmd(bare, "rev-parse", "refs/heads/icaro/issue-7"); got != head {
		t.Fatalf("allowed branch at %q, want %s", got, head)
	}

	run(t, work, "tag", "v1")
	for name, args := range map[string][]string{
		"default branch": {"push", "origin", "HEAD:refs/heads/main"},
		"tag":            {"push", "origin", "refs/tags/v1"},
		"delete":         {"push", "origin", "--delete", "icaro/issue-7"},
		"mixed":          {"push", "origin", "HEAD:refs/heads/icaro/issue-7", "HEAD:refs/heads/other"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := gitCmd(work, args...)
			if err == nil || !strings.Contains(out, "[remote rejected]") || !strings.Contains(out, "Icaro refused this push") {
				t.Fatalf("push succeeded or said nothing: %v\n%s", err, out)
			}
		})
	}
	for _, ref := range []string{"refs/heads/main", "refs/tags/v1", "refs/heads/other"} {
		if got, err := gitCmd(bare, "rev-parse", "--verify", "--quiet", ref); err == nil {
			t.Errorf("%s reached the remote: %s", ref, got)
		}
	}
	if got, _ := gitCmd(bare, "rev-parse", "refs/heads/icaro/issue-7"); got != head {
		t.Fatalf("the refused delete moved the branch: %q", got)
	}
	if len(*refused) < 4 {
		t.Fatalf("refusals %+v", *refused)
	}

	// A large push goes out in chunks; the commands are still read first
	// and the pack is forwarded whole.
	blob := make([]byte, 3<<20)
	_, _ = rand.Read(blob)
	if err := os.WriteFile(filepath.Join(work, "big.bin"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, work, "add", "big.bin")
	run(t, work, "commit", "-q", "-m", "big")
	run(t, work, "push", "-q", "origin", "HEAD:refs/heads/icaro/issue-7")
	head = run(t, work, "rev-parse", "HEAD")
	if got, _ := gitCmd(bare, "rev-parse", "refs/heads/icaro/issue-7"); got != head {
		t.Fatalf("large push: branch at %q, want %s", got, head)
	}
}
