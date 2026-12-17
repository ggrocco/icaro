package cli

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"icaro/internal/clientconfig"
	"icaro/internal/daemon"
	"icaro/internal/integration"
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

const hookedYAML = `version: 1
name: hooked
triggers:
  - integration: webhook
    event: received
  - type: cron
    cron: "0 3 * * *"
steps:
  - id: noop
    image: mirror.gcr.io/library/alpine:3.24
    command: "true"
`

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := integration.ExecGit(context.Background(), dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...); err != nil {
		t.Fatal(err)
	}
}

func layout(t *testing.T) *clientconfig.Settings {
	t.Helper()
	cfg, err := (&Options{}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestIntegrationCommands(t *testing.T) {
	startDaemon(t)
	dir := t.TempDir()

	wantCLI(t, []string{"integration", "list"}, "NAME", "github", "webhook")
	wantCLI(t, []string{"integration", "list", "--json"}, `"name": "github"`)
	wantCLI(t, []string{"integration", "show", "github"}, "github (pack builtin", "hosts:", "event  ", "action github.", "checks github.check-runs (default, fallback statuses, annotations up to 1000, rerun): target{repo:string!, sha:string!}", "checks github.statuses: target{")
	wantCLI(t, []string{"integration", "show", "github", "--manifest"}, "name: github")
	wantCLI(t, []string{"integration", "show", "--json", "github"}, `"name": "github"`)
	failCLI(t, "", "integration", "show", "nope")
	wantCLI(t, []string{"integration", "status"}, "PACK", "builtin")
	wantCLI(t, []string{"integration", "status", "--json"}, `"packs"`)
	good := writeFile(t, dir, "acme.yaml", acmeManifest)

	// The local pack: edit commits a manifest, a second identical edit is
	// a no-op, and a missing file fails before reaching the daemon.
	wantCLI(t, []string{"integration", "edit", "acme", "-f", good}, "committed ", "to pack local")
	wantCLI(t, []string{"integration", "edit", "acme", "-f", good}, "unchanged")
	out, err := runCLI(t, acmeManifest, "integration", "edit", "acme", "-f", "-")
	if err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("edit from stdin: %v %s", err, out)
	}
	failCLI(t, "no such file", "integration", "edit", "acme", "-f", dir+"/absent.yaml")
	failCLI(t, "", "integration", "edit", "acme", "-f", writeFile(t, dir, "broken.yaml", "version: 1\nname: acme\nhosts: 3\n"))
}

func TestCredentialCommands(t *testing.T) {
	startDaemon(t)

	out, err := runCLI(t, "y\nghp_secret\n", "credential", "add", "github")
	wantCLI(t, []string{"credential", "list"}, "github.token", "api.github.com")
	if err != nil || !strings.Contains(out, "github.token will only be sent to: api.github.com") || !strings.Contains(out, "stored github.token") {
		t.Fatalf("add: %v\n%s", err, out)
	}
	out, err = runCLI(t, "s3cret", "credential", "add", "github", "webhook_secret", "--yes")
	if err != nil || !strings.Contains(out, "verifies inbound webhooks") {
		t.Fatalf("add webhook secret: %v\n%s", err, out)
	}
	out, err = runCLI(t, "tok\n", "credential", "add", "github", "token", "--yes", "--host", "ghe.example.com")
	if err != nil || !strings.Contains(out, "only be sent to: ghe.example.com") {
		t.Fatalf("add with --host: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "no\n", "credential", "add", "github"); err == nil || !strings.Contains(err.Error(), "not stored") {
		t.Fatalf("declined add: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "\n", "credential", "add", "github", "--yes"); err == nil || !strings.Contains(err.Error(), "empty value") {
		t.Fatalf("empty value: %v\n%s", err, out)
	}
	failCLI(t, "", "credential", "add", "nope", "--yes")

	// A GitHub App key is a multi-line PEM: read whole from stdin or --file,
	// and checked by the daemon before it is stored.
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	if out, err := runCLI(t, keyPEM, "credential", "add", "github", "app_private_key", "--yes"); err != nil || !strings.Contains(out, "stored github.app_private_key") {
		t.Fatalf("pem on stdin: %v\n%s", err, out)
	}
	keyFile := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyFile, []byte(keyPEM+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI(t, "", "credential", "add", "github", "app_private_key", "--yes", "--file", keyFile); err != nil || !strings.Contains(out, "stored github.app_private_key") {
		t.Fatalf("pem from --file: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n", "credential", "add", "github", "app_private_key", "--yes"); err == nil || !strings.Contains(err.Error(), "not an RSA private key") {
		t.Fatalf("a bad key is refused: %v\n%s", err, out)
	}
	failCLI(t, "no such file", "credential", "add", "github", "app_id", "--yes", "--file", filepath.Join(t.TempDir(), "none"))

	wantCLI(t, []string{"credential", "list"}, "NAME", "github.token", "github.webhook_secret", "ghe.example.com")
	failCLI(t, "pass --yes", "credential", "remove", "github.token")
	mustCLI(t, "credential", "remove", "github.token", "--yes")
	failCLI(t, "", "credential", "remove", "github.token", "--yes")
}

func TestWebhookDeliveriesAndSchedules(t *testing.T) {
	startDaemon(t)
	cfg := layout(t)
	dir := t.TempDir()
	mustCLI(t, "workflow", "apply", writeFile(t, dir, "hooked.yaml", hookedYAML))

	out := wantCLI(t, []string{"integration", "webhook-tokens"}, "hooked\tPOST ", "/hooks/webhook/")
	wantCLI(t, []string{"integration", "webhook-tokens", "--json"}, `"workflow": "hooked"`)
	rotated := wantCLI(t, []string{"integration", "webhook-tokens", "--rotate", "hooked"}, "hooked\tPOST ")
	if rotated == out {
		t.Errorf("rotate kept the token: %s", out)
	}
	failCLI(t, "", "integration", "webhook-tokens", "--rotate", "nope")
	path := rotated[strings.Index(rotated, "/hooks/"):]
	path = strings.TrimSpace(path)

	// Deliver one webhook over the socket, like a local tunnel would.
	hc := daemon.HTTPClient(cfg.Layout(), 0)
	req, _ := http.NewRequest(http.MethodPost, daemon.SocketBaseURL+path, strings.NewReader(`{"hello":"world"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", "req-1")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("hook: %s", resp.Status)
	}

	out = wantCLI(t, []string{"deliveries", "list"}, "ID", "webhook", "processed")
	id := strings.Fields(strings.Split(out, "\n")[1])[0]
	wantCLI(t, []string{"deliveries", "list", "--json", "--integration", "webhook", "--status", "processed", "--limit", "5"}, `"id": "`+id+`"`)
	wantCLI(t, []string{"deliveries", "get", id}, `"integration": "webhook"`)
	failCLI(t, "", "deliveries", "get", "nope")

	out = wantCLI(t, []string{"deliveries", "redeliver", id}, "delivery ", "hooked (received)")
	var red struct {
		DeliveryID string `json:"delivery_id"`
	}
	if err := json.Unmarshal([]byte(mustCLI(t, "deliveries", "redeliver", "--json", id)), &red); err != nil || red.DeliveryID == "" {
		t.Fatalf("redeliver --json: %v", err)
	}
	wantCLI(t, []string{"deliveries", "list"}, "redelivery of "+id)
	failCLI(t, "", "deliveries", "redeliver", "nope")
	_ = out

	wantCLI(t, []string{"schedules"}, "WORKFLOW", "hooked", "0 3 * * *")
}
