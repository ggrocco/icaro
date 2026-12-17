package container

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"icaro/internal/doctor"
)

// TestComputerRuntimeCheck walks the runtime order of ADR 0053,
// invariant 3, as doctor reports it: Kata, then gVisor, then runc only on
// Docker Desktop; runc set by hand is a warning, and a profile that
// cannot start is an error.
func TestComputerRuntimeCheck(t *testing.T) {
	ctx := context.Background()
	oldDev, oldKata := kvmDevice, kataCheck
	t.Cleanup(func() { kvmDevice, kataCheck = oldDev, oldKata })
	dev := t.TempDir() + "/kvm"
	if err := os.WriteFile(dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	noKVM := t.TempDir() + "/none"
	kvmDevice, kataCheck = noKVM, func(context.Context) error { return nil }

	run := func(e RuntimeEngine, profiles map[string]string, desktop bool) doctor.Result {
		t.Helper()
		return ComputerRuntimeCheck(e, profiles, desktop).Run(ctx)
	}
	want := func(r doctor.Result, sev doctor.Severity, parts ...string) {
		t.Helper()
		if r.Severity != sev {
			t.Fatalf("severity %s, want %s: %s", r.Severity, sev, r.Detail)
		}
		for _, p := range parts {
			if !strings.Contains(r.Detail, p) {
				t.Fatalf("%q not in %q", p, r.Detail)
			}
		}
	}

	f := &runtimeFake{ping: errors.New("down")}
	want(run(f, nil, false), doctor.OK, "no computer profiles")
	want(run(nil, map[string]string{"web": ""}, false), doctor.Skipped, "docker unreachable")
	want(run(f, map[string]string{"web": ""}, false), doctor.Skipped, "docker unreachable")
	f.ping, f.list = nil, errors.New("boom")
	want(run(f, map[string]string{"web": ""}, false), doctor.Error, "boom")
	f.list = nil

	// Neither Kata nor gVisor, and not Docker Desktop: a profile without
	// a runtime cannot start, and the way out is named.
	f.runtimes = []string{"runc"}
	r := run(f, map[string]string{"web": "", "portal": ""}, false)
	want(r, doctor.Error, "computer profiles portal, web set no runtime", "runsc install", "runtime: runc")

	// runc written by hand there is a warning, with no better runtime to
	// offer than installing one.
	r = run(f, map[string]string{"web": "runc"}, false)
	want(r, doctor.Warning, "computer profiles web run their browser on runc", "install gVisor or Kata")
	if strings.Contains(r.Detail, "works here") {
		t.Fatalf("nothing stronger is here: %s", r.Detail)
	}

	// Docker Desktop: runc inside its VM, said as information, set or not.
	want(run(f, map[string]string{"web": "", "old": "runc"}, true), doctor.OK,
		"computer profiles old, web run on runc inside Docker Desktop's VM")

	// gVisor registered: the default, and runc by hand is a warning that
	// names it.
	f.runtimes = []string{"runc", "runsc"}
	want(run(f, map[string]string{"web": "", "fast": "runc"}, false), doctor.Warning,
		"computer profiles fast run their browser on runc", "though gVisor (runsc) works here", "remove their runtime setting")
	want(run(f, map[string]string{"web": "", "pinned": "runsc"}, true), doctor.OK, "pinned: runsc, web: runsc")

	// Kata usable: it comes first.
	kvmDevice = dev
	want(run(f, map[string]string{"web": "", "fast": "runc"}, false), doctor.Warning, "though Kata works here")
	want(run(f, map[string]string{"web": ""}, false), doctor.OK, "web: "+KataRuntime)
	want(run(f, map[string]string{"vm": KataRuntime}, false), doctor.OK, "vm: "+KataRuntime)

	// A runtime set by hand that is not there.
	want(run(f, map[string]string{"web": "youki"}, false), doctor.Error, `web uses "youki", which Docker has not registered`)
	kataCheck = func(context.Context) error { return errors.New("kata-runtime check failed: no VT-x") }
	want(run(f, map[string]string{"vm": KataRuntime, "web": ""}, false), doctor.Error, `vm uses "`+KataRuntime+`", which cannot start here`, "VT-x")
	// With Kata failing, gVisor is the default again.
	want(run(f, map[string]string{"web": ""}, false), doctor.OK, "web: runsc")
}
