package localcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const acmeManifest = `version: 1
name: acme
description: Acme ticketing
hosts: [api.acme.dev]
auth:
  token: { kind: bearer, credential: token }
triggers:
  verify: { kind: hmac-sha256, header: X-Acme-Signature, encoding: hex }
  delivery_id: "${{ headers['x-acme-delivery'] }}"
  events:
    ticket.opened:
      match: "body.event == 'opened'"
      payload:
        ticket: "${{ body.ticket.id }}"
actions:
  close-ticket:
    inputs:
      ticket: { type: number, required: true }
    request:
      method: POST
      url: "https://api.acme.dev/tickets/${{ input.ticket }}/close"
      auth: token
    outputs:
      status: "${{ response.body.status }}"
`

// acmeRepo creates a git repo holding one third-party manifest.
func acmeRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "acme-pack")
	if err := os.MkdirAll(filepath.Join(repo, "manifests"), 0o750); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "--quiet")
	writeFile(t, filepath.Join(repo, "manifests"), "acme.yaml", acmeManifest)
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "--quiet", "-m", "acme")
	return repo
}

// The offline manifest tools need no daemon.
func TestIntegrationOfflineCommands(t *testing.T) {
	daemonEnv(t)
	dir := t.TempDir()
	wantCLI(t, []string{"integration", "schema"}, `"$schema"`)
	good := writeFile(t, dir, "acme.yaml", acmeManifest)
	wantCLI(t, []string{"integration", "validate", good}, "valid: acme")
	failCLI(t, "issue(s)", "integration", "validate", writeFile(t, dir, "bad.yaml", "version: 1\nname: Bad Name\n"))
	failCLI(t, "no such file", "integration", "validate", dir+"/absent.yaml")
	// The local pack has no remote to push to.
	failCLI(t, "", "integration", "push", "local")
}

func TestIntegrationPackLifecycle(t *testing.T) {
	startDaemon(t)
	repo := acmeRepo(t)

	// Without --yes the summary is shown and a "no" keeps nothing.
	out, err := runCLI(t, "n\n", "integration", "add", "file://"+repo)
	if err == nil || !strings.Contains(out, "Activate this pack?") || !strings.Contains(out, "acme") {
		t.Fatalf("add without consent: %v\n%s", err, out)
	}
	out, err = runCLI(t, "yes\n", "integration", "add", "file://"+repo, "--name", "acme-pack")
	if err != nil || !strings.Contains(out, "installed pack acme-pack") {
		t.Fatalf("add: %v\n%s", err, out)
	}
	wantCLI(t, []string{"integration", "list"}, "acme", "acme-pack")
	failCLI(t, "", "integration", "add", "file://"+filepath.Join(t.TempDir(), "missing"), "--yes")

	// An empty pack (no manifests) is refused.
	empty := filepath.Join(t.TempDir(), "empty-pack")
	if err := os.MkdirAll(empty, 0o750); err != nil {
		t.Fatal(err)
	}
	gitIn(t, empty, "init", "--quiet")
	writeFile(t, empty, "README", "nothing")
	gitIn(t, empty, "add", ".")
	gitIn(t, empty, "commit", "--quiet", "-m", "empty")
	failCLI(t, "no valid manifests", "integration", "add", "file://"+empty, "--yes")

	// Update pulls the new commit and prints the new summary.
	writeFile(t, filepath.Join(repo, "manifests"), "acme.yaml", strings.Replace(acmeManifest, "Acme ticketing", "Acme tickets v2", 1))
	gitIn(t, repo, "commit", "--quiet", "-am", "v2")
	wantCLI(t, []string{"integration", "update", "acme-pack"}, "acme")
	failCLI(t, "", "integration", "update", "nope")
	failCLI(t, "", "integration", "push", "nope")

	failCLI(t, "pass --yes", "integration", "remove", "acme-pack")
	mustCLI(t, "integration", "remove", "acme-pack", "--yes")
	failCLI(t, "", "integration", "remove", "acme-pack", "--yes")
}
