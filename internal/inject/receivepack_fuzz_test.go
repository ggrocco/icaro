package inject

import (
	"bytes"
	"strings"
	"testing"
)

// FuzzReceivePackCommands feeds untrusted receive-pack request bodies to
// the command-list reader and the push limit (ADR 0063 §7). It checks
// that reading never panics, never consumes past the head it returns,
// and that every command the policy allows really names a listed branch.
func FuzzReceivePackCommands(f *testing.F) {
	f.Add([]byte(pushBody("report-status side-band-64k", oidA+" "+oidB+" refs/heads/icaro/issue-7")))
	f.Add([]byte(pushBody("", oidA+" "+zero+" refs/heads/icaro/issue-7", zero+" "+oidB+" refs/tags/v1")))
	f.Add([]byte(string(pktLine("shallow "+oidA+"\n")) + pushBody("atomic", oidA+" "+oidB+" refs/heads/main") + "PACK"))
	f.Add([]byte("0000"))
	f.Add([]byte("00"))
	f.Add([]byte(pushBody("", "push-cert\x00report-status")))
	policy, err := NewPushPolicy([]string{"icaro/issue-7", "icaro/tmp-*"})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		p, err := ReadReceivePack(bytes.NewReader(body))
		if err != nil {
			return
		}
		if !bytes.HasPrefix(body, p.Head) || len(p.Head) > maxReceivePackHead {
			t.Fatalf("head is not a prefix of the body")
		}
		for _, c := range p.Commands {
			if len(policy.Check([]RefCommand{c})) > 0 {
				continue
			}
			branch, ok := strings.CutPrefix(c.Ref, "refs/heads/")
			if !ok || c.Delete() || (branch != "icaro/issue-7" && !strings.HasPrefix(branch, "icaro/tmp-")) {
				t.Fatalf("allowed %+v", c)
			}
		}
		_ = RefusalReport(p, policy.Check(p.Commands))
	})
}
