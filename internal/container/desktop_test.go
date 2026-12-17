package container

import (
	"slices"
	"strings"
	"testing"
)

// TestAgentSpecNoDesktop: an agent container is never a desktop: a
// desktop is a computer, in its own container (ADR 0053, settled question
// 3), so an agent image's own launcher, display and large /dev/shm are
// never asked for.
func TestAgentSpecNoDesktop(t *testing.T) {
	plain, _ := AgentSpec{Name: "s", Image: "ghcr.io/ggrocco/icaro-agent-browser:latest"}.Build()
	if plain.HostConfig.ShmSize != 0 || strings.Join(plain.Entrypoint, " ") != strings.Join(KeepAlive, " ") {
		t.Fatalf("%+v", plain)
	}
	for _, e := range plain.Env {
		if strings.HasPrefix(e, "ICARO_DESKTOP") || strings.HasPrefix(e, "DISPLAY=") {
			t.Fatalf("%v", plain.Env)
		}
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
