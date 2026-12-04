package container

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// IsMicroVM reports whether runtime runs containers in a microVM: Kata
// Containers, by its containerd shim name (io.containerd.kata.v2, or a
// hypervisor-specific io.containerd.kata-<hv>.v2) or a name registered
// in daemon.json (kata, kata-runtime, kata-qemu, kata-clh, kata-fc).
// Every branch on the runtime asks this (ADR 0042).
func IsMicroVM(runtime string) bool {
	r := strings.ToLower(runtime)
	if strings.HasPrefix(r, "io.containerd.kata") && strings.HasSuffix(r, ".v2") {
		return true
	}
	return r == "kata" || strings.HasPrefix(r, "kata-")
}

// isShim reports a runtime Docker starts as a containerd shim by name,
// which `docker info` does not list as registered.
func isShim(runtime string) bool { return strings.HasPrefix(runtime, "io.containerd.") }

// kvmDevice is the device a microVM runtime needs (a variable for tests).
var kvmDevice = "/dev/kvm"

// checkKVM reports whether this host can start a microVM: /dev/kvm
// exists and the daemon's user may open it.
func checkKVM() error {
	f, err := os.OpenFile(kvmDevice, os.O_RDWR, 0)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%s does not exist: this host has no hardware virtualization (on Docker Desktop and in VMs without nested virtualization, microVM profiles cannot start)", kvmDevice)
	case err != nil:
		return fmt.Errorf("cannot open %s: %w (add the daemon's user to the kvm group)", kvmDevice, err)
	}
	return f.Close()
}

// kataCheck runs `kata-runtime check`, when Kata's CLI is installed (a
// variable for tests).
var kataCheck = func(ctx context.Context) error {
	bin, err := exec.LookPath("kata-runtime")
	if err != nil {
		return errors.New("kata-runtime is not installed (install Kata Containers 3.x)")
	}
	out, err := exec.CommandContext(ctx, bin, "check", "--no-network-checks").CombinedOutput() //nolint:gosec // a fixed command
	if err != nil {
		return fmt.Errorf("kata-runtime check failed: %s", strings.TrimSpace(lastLine(string(out))))
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}
