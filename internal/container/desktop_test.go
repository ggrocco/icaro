package container

import (
	"slices"
	"strings"
	"testing"
)

// TestAgentSpecDesktop: a desktop session runs the image's launcher with
// a larger /dev/shm and the display env, and keeps the baseline.
func TestAgentSpecDesktop(t *testing.T) {
	spec, _ := AgentSpec{Name: "s", Image: "i", Desktop: &Desktop{Resolution: "1280x800", ShmBytes: 2 << 30}}.Build()
	hc := spec.HostConfig
	if strings.Join(spec.Entrypoint, " ") != "icaro-desktop" || hc.ShmSize != 2<<30 {
		t.Fatalf("%v %d", spec.Entrypoint, hc.ShmSize)
	}
	for _, e := range []string{"ICARO_DESKTOP=1", "ICARO_DESKTOP_RESOLUTION=1280x800", "DISPLAY=:99"} {
		if !slices.Contains(spec.Env, e) {
			t.Errorf("env lacks %s: %v", e, spec.Env)
		}
	}
	if !hc.ReadonlyRootfs || strings.Join(hc.CapDrop, ",") != "ALL" || !slices.Contains(hc.SecurityOpt, "no-new-privileges") {
		t.Fatalf("baseline changed: %+v", hc)
	}
	custom, _ := AgentSpec{Name: "s", Image: "i", Command: []string{"x"}, Desktop: &Desktop{Resolution: "640x480"}}.Build()
	if strings.Join(custom.Entrypoint, " ") != "x" {
		t.Fatalf("an explicit command wins: %v", custom.Entrypoint)
	}
	plain, _ := AgentSpec{Name: "s", Image: "i"}.Build()
	if plain.HostConfig.ShmSize != 0 || slices.Contains(plain.Env, "ICARO_DESKTOP=1") || strings.Join(plain.Entrypoint, " ") != strings.Join(KeepAlive, " ") {
		t.Fatalf("%+v", plain)
	}
}

func TestIsMicroVM(t *testing.T) {
	for rt, want := range map[string]bool{
		"io.containerd.kata.v2": true, "io.containerd.kata-fc.v2": true, "kata": true, "kata-qemu": true, "Kata-CLH": true,
		"": false, "runsc": false, "runc": false, "io.containerd.runc.v2": false, "katana": false, "io.containerd.kata": false,
	} {
		if IsMicroVM(rt) != want {
			t.Errorf("%q: %v", rt, !want)
		}
	}
	vm, _ := AgentSpec{Name: "s", Image: "i", Runtime: "io.containerd.kata.v2", Egress: Attachment{Hosts: []string{"icaro-egress:10.0.0.2"}}}.Build()
	if !slices.Contains(vm.Env, "ICARO_MICROVM=1") || vm.HostConfig.Runtime != "io.containerd.kata.v2" || len(vm.HostConfig.ExtraHosts) != 1 {
		t.Fatalf("%+v", vm)
	}
	gv, _ := AgentSpec{Name: "s", Image: "i", Runtime: "runsc"}.Build()
	if slices.Contains(gv.Env, "ICARO_MICROVM=1") {
		t.Fatal("gVisor is not a microVM")
	}
}
