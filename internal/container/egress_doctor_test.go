package container

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"icaro/internal/container/docker"
	"icaro/internal/doctor"
)

type netFake struct {
	ping, list, remove error
	nets               []docker.NetworkInfo
	removed            []string
}

func (f *netFake) Ping(context.Context) error { return f.ping }
func (f *netFake) ListNetworks(_ context.Context, prefix string) ([]docker.NetworkInfo, error) {
	if prefix != "icaro-egress-" {
		return nil, errors.New("unexpected prefix " + prefix)
	}
	return f.nets, f.list
}
func (f *netFake) RemoveNetwork(_ context.Context, name string) error {
	f.removed = append(f.removed, name)
	return f.remove
}

// TestEgressNetworkCheck: a non-internal egress network is an error; the
// fix removes only the unused ones.
func TestEgressNetworkCheck(t *testing.T) {
	ctx := context.Background()
	f := &netFake{ping: errors.New("down")}
	c := EgressNetworkCheck(f)
	if r := c.Run(ctx); r.Severity != doctor.Skipped {
		t.Fatalf("unreachable: %+v", r)
	}
	f.ping, f.list = nil, errors.New("boom")
	if r := c.Run(ctx); r.Severity != doctor.Error || !strings.Contains(r.Detail, "boom") {
		t.Fatalf("list error: %+v", r)
	}
	f.list = nil
	f.nets = []docker.NetworkInfo{{Name: "icaro-egress-claude", Internal: true}}
	if r := c.Run(ctx); r.Severity != doctor.OK {
		t.Fatalf("internal: %+v", r)
	}
	f.nets = append(f.nets, docker.NetworkInfo{Name: "icaro-egress-ab12-shell"}, docker.NetworkInfo{Name: "icaro-egress-codex", Containers: 2})
	r := c.Run(ctx)
	if r.Severity != doctor.Error || !strings.Contains(r.Detail, "icaro-egress-ab12-shell, icaro-egress-codex") ||
		!strings.Contains(r.Detail, "icaro-egress-codex (2 container(s))") || r.Fix == nil {
		t.Fatalf("not internal: %+v", r)
	}
	f.remove = errors.New("in use")
	if _, err := r.Fix(ctx); err == nil {
		t.Fatal("fix error must surface")
	}
	f.remove, f.removed = nil, nil
	if msg, err := r.Fix(ctx); err != nil || !strings.Contains(msg, "icaro-egress-ab12-shell") || len(f.removed) != 1 {
		t.Fatalf("fix: %q %v %v", msg, err, f.removed)
	}
	// Only networks in use: nothing to fix automatically.
	f.nets = []docker.NetworkInfo{{Name: "icaro-egress-codex", Containers: 1}}
	if r := c.Run(ctx); r.Severity != doctor.Error || r.Fix != nil {
		t.Fatalf("in use: %+v", r)
	}
}

// TestNetworkMismatch: an existing network is reused only when it is
// internal (if asked) and carries the requested labels.
func TestNetworkMismatch(t *testing.T) {
	labels := map[string]string{LabelEgress: "claude"}
	ok := docker.NetworkInfo{Name: "n", Internal: true, Labels: map[string]string{LabelEgress: "claude", "x": "y"}}
	if err := docker.NetworkMismatch(ok, true, labels); err != nil {
		t.Fatal(err)
	}
	if err := docker.NetworkMismatch(docker.NetworkInfo{Name: "n", Labels: labels}, true, labels); err == nil || !strings.Contains(err.Error(), "not internal") {
		t.Fatalf("not internal: %v", err)
	}
	if err := docker.NetworkMismatch(docker.NetworkInfo{Name: "n"}, false, nil); err != nil {
		t.Fatalf("no requirements: %v", err)
	}
	if err := docker.NetworkMismatch(docker.NetworkInfo{Name: "n", Internal: true, Labels: map[string]string{LabelEgress: "other"}}, true, labels); err == nil || !strings.Contains(err.Error(), "not created by Ícaro") {
		t.Fatalf("foreign labels: %v", err)
	}
}

type lookupFake map[string][]string

func (f lookupFake) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}
	return out, nil
}

func TestEgressPrivateHostsCheck(t *testing.T) {
	res := lookupFake{
		"api.anthropic.com":    {"160.79.104.10"},
		"registry.lan":         {"192.168.1.20"},
		"host.docker.internal": {"172.17.0.1"},
		"mixed.example":        {"10.0.0.1", "93.184.216.34"},
		"already-opted-in.lan": {"192.168.1.30"},
		"empty.example":        {},
	}
	ctx := context.Background()
	ok := EgressPrivateHostsCheck(map[string][]string{
		"claude": {"api.anthropic.com", "*.npmjs.org", "mixed.example", "private:already-opted-in.lan", "unknown.example", "empty.example",
			"api.anthropic.com:8443", "private:already-opted-in.lan:5000", "[2606:4700::1111]", "not a host"},
		"none": {},
	}, res).Run(ctx)
	if ok.Severity != doctor.OK {
		t.Fatalf("public, wildcard, mixed, opted-in and unresolvable hosts pass: %+v", ok)
	}
	got := EgressPrivateHostsCheck(map[string][]string{
		"web":    {"registry.lan:5000", "api.anthropic.com"},
		"claude": {"host.docker.internal", "10.0.0.5", "93.184.216.34", "[fd00::1]:443"},
	}, res).Run(ctx)
	if got.Severity != doctor.Warning || got.Fix != nil {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{"claude: host.docker.internal, claude: 10.0.0.5, claude: [fd00::1]:443, web: registry.lan:5000", "private:<entry>"} {
		if !strings.Contains(got.Detail, want) {
			t.Fatalf("missing %q in %q", want, got.Detail)
		}
	}
}
