package container

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"icaro/internal/doctor"
)

type runtimeFake struct {
	ping, list error
	runtimes   []string
}

func (f *runtimeFake) Ping(context.Context) error { return f.ping }
func (f *runtimeFake) Runtimes(context.Context) ([]string, error) {
	return f.runtimes, f.list
}

func TestRuntimeCheck(t *testing.T) {
	ctx := context.Background()
	f := &runtimeFake{ping: errors.New("down")}
	if r := RuntimeCheck(f, nil).Run(ctx); r.Severity != doctor.OK || !strings.Contains(r.Detail, "default runtime") {
		t.Fatalf("no runtime configured needs no engine: %+v", r)
	}
	c := RuntimeCheck(f, map[string]string{"claude": "runsc", "workflow": "runsc", "codex": "youki"})
	if r := c.Run(ctx); r.Severity != doctor.Skipped {
		t.Fatalf("unreachable: %+v", r)
	}
	f.ping, f.list = nil, errors.New("boom")
	if r := c.Run(ctx); r.Severity != doctor.Error || r.Detail != "boom" {
		t.Fatalf("info error: %+v", r)
	}
	f.list, f.runtimes = nil, []string{"io.containerd.runc.v2", "runc", "runsc"}
	r := c.Run(ctx)
	if r.Severity != doctor.Error || !strings.Contains(r.Detail, `codex uses "youki"`) || strings.Contains(r.Detail, "claude") ||
		!strings.Contains(r.Detail, "registered: io.containerd.runc.v2, runc, runsc") || !strings.Contains(r.Detail, "runsc install") {
		t.Fatalf("missing runtime: %+v", r)
	}
	f.runtimes = append(f.runtimes, "youki")
	if r := c.Run(ctx); r.Severity != doctor.OK || r.Detail != "claude: runsc, codex: youki, workflow: runsc" {
		t.Fatalf("all registered: %+v", r)
	}
}

func TestRuntimeCheckMicroVM(t *testing.T) {
	ctx := context.Background()
	oldDev, oldKata := kvmDevice, kataCheck
	t.Cleanup(func() { kvmDevice, kataCheck = oldDev, oldKata })
	dev := t.TempDir() + "/kvm"
	if err := os.WriteFile(dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	kvmDevice = dev
	kataCheck = func(context.Context) error { return nil }
	f := &runtimeFake{runtimes: []string{"runc"}}
	// Docker starts the shim by name: it need not be registered.
	c := RuntimeCheck(f, map[string]string{"browser": "io.containerd.kata.v2"})
	if r := c.Run(ctx); r.Severity != doctor.OK || r.Detail != "browser: io.containerd.kata.v2" {
		t.Fatalf("%+v", r)
	}
	kataCheck = func(context.Context) error { return errors.New("kata-runtime check failed: no VT-x") }
	if r := c.Run(ctx); r.Severity != doctor.Error || !strings.Contains(r.Detail, "microVM profiles browser cannot start") || !strings.Contains(r.Detail, "VT-x") {
		t.Fatalf("%+v", r)
	}
	kvmDevice = t.TempDir() + "/none"
	if r := c.Run(ctx); r.Severity != doctor.Error || !strings.Contains(r.Detail, "no hardware virtualization") {
		t.Fatalf("%+v", r)
	}
	kvmDevice = t.TempDir() // a directory cannot be opened read-write
	if r := c.Run(ctx); r.Severity != doctor.Error || !strings.Contains(r.Detail, "kvm group") {
		t.Fatalf("%+v", r)
	}
	// A registered name ("kata") is still checked against docker info.
	kvmDevice, kataCheck = dev, func(context.Context) error { return nil }
	if r := RuntimeCheck(f, map[string]string{"browser": "kata"}).Run(ctx); r.Severity != doctor.Error || !strings.Contains(r.Detail, `browser uses "kata"`) {
		t.Fatalf("%+v", r)
	}
}

func TestKataCheckCommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := kataCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho checking\necho 'ERROR: no KVM' >&2\nexit 1\n"
	if err := os.WriteFile(dir+"/kata-runtime", []byte(script), 0o755); err != nil { //nolint:gosec // an executable test stub
		t.Fatal(err)
	}
	if err := kataCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "ERROR: no KVM") {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/kata-runtime", []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // an executable test stub
		t.Fatal(err)
	}
	if err := kataCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lastLine("one") != "one" {
		t.Fatal("lastLine")
	}
}
