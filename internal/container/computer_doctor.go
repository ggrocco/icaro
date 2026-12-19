package container

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"icaro/internal/doctor"
)

// ComputerRuntimeCheck reports how computers are isolated (ADR 0053,
// invariant 3). A computer profile without a runtime runs on Kata where
// the host has KVM and passes `kata-runtime check`, else on gVisor when
// Docker has runsc registered, else on runc only on Docker Desktop,
// inside its VM. profiles maps each computer profile to its runtime
// setting ("" for that default); dockerDesktop is whether this host is
// Docker Desktop, which has neither Kata nor gVisor.
//
// It is an error when a profile cannot start: no runtime set and nothing
// to default to, or a runtime that is not there. It warns about a profile
// set to runc, which shares the host's kernel with the browser, and says
// so plainly when Kata or gVisor would work instead.
func ComputerRuntimeCheck(e RuntimeEngine, profiles map[string]string, dockerDesktop bool) doctor.Check {
	return doctor.Func("computer runtimes", func(ctx context.Context) doctor.Result {
		if len(profiles) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no computer profiles"}
		}
		if e == nil || e.Ping(ctx) != nil {
			return doctor.Result{Severity: doctor.Skipped, Detail: "docker unreachable"}
		}
		registered, err := e.Runtimes(ctx)
		if err != nil {
			return doctor.Result{Severity: doctor.Error, Detail: err.Error()}
		}
		kataErr := checkKVM()
		if kataErr == nil {
			kataErr = kataCheck(ctx)
		}
		stronger, strongerName := "", ""
		switch {
		case kataErr == nil:
			stronger, strongerName = KataRuntime, "Kata"
		case slices.Contains(registered, "runsc"):
			stronger, strongerName = "runsc", "gVisor (runsc)"
		}
		var ok, weak, bare, desktop, stuck, missing []string
		for _, name := range slices.Sorted(maps.Keys(profiles)) {
			switch rt := profiles[name]; {
			case rt == "runc" && stronger != "":
				weak = append(weak, name)
			case rt == "runc" && dockerDesktop:
				desktop = append(desktop, name)
			case rt == "runc":
				bare = append(bare, name)
			case rt == "" && stronger != "":
				ok = append(ok, name+": "+stronger)
			case rt == "" && dockerDesktop:
				desktop = append(desktop, name)
			case rt == "":
				stuck = append(stuck, name)
			case IsMicroVM(rt) && kataErr != nil:
				missing = append(missing, fmt.Sprintf("%s uses %q, which cannot start here: %v", name, rt, kataErr))
			case slices.Contains(registered, rt) || isShim(rt):
				ok = append(ok, name+": "+rt)
			default:
				missing = append(missing, fmt.Sprintf("%s uses %q, which Docker has not registered", name, rt))
			}
		}
		if len(stuck) > 0 || len(missing) > 0 {
			var parts []string
			if len(stuck) > 0 {
				parts = append(parts, fmt.Sprintf(
					"computer profiles %s set no runtime, and this host has neither Kata (/dev/kvm and `kata-runtime check`) nor gVisor registered with Docker, so their computers cannot start; install gVisor (`sudo runsc install -- --host-uds=open` and restart Docker) or Kata, or write `runtime: runc` in the profile to accept the weaker isolation",
					strings.Join(stuck, ", ")))
			}
			parts = append(parts, missing...)
			return doctor.Result{Severity: doctor.Error, Detail: strings.Join(parts, "; ")}
		}
		var warn []string
		if len(weak) > 0 {
			warn = append(warn, fmt.Sprintf(
				"computer profiles %s run their browser on runc, which shares the host's kernel with it, though %s works here; remove their runtime setting to use it",
				strings.Join(weak, ", "), strongerName))
		}
		if len(bare) > 0 {
			warn = append(warn, fmt.Sprintf(
				"computer profiles %s run their browser on runc, which shares the host's kernel with it; install gVisor or Kata to isolate it",
				strings.Join(bare, ", ")))
		}
		if len(warn) > 0 {
			return doctor.Result{Severity: doctor.Warning, Detail: strings.Join(warn, "; ")}
		}
		detail := strings.Join(ok, ", ")
		if len(desktop) > 0 {
			// Docker Desktop has neither Kata nor gVisor: its VM is the
			// boundary (ADR 0053, "weaker on macOS").
			detail = strings.TrimPrefix(detail+"; ", "; ") + fmt.Sprintf(
				"computer profiles %s run on runc inside Docker Desktop's VM, which has neither Kata nor gVisor", strings.Join(desktop, ", "))
		}
		return doctor.Result{Severity: doctor.OK, Detail: detail}
	})
}
