package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"icaro/internal/config"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/netguard"
	"icaro/internal/platform"
	"icaro/internal/store"
)

// ComputerChecks is the CheckFactory form of the computer checks (ADR
// 0053), for the daemon and for `icaro doctor` without a daemon.
func ComputerChecks(_ context.Context, cfg *config.Config, st *store.Store, eng *docker.Engine) []doctor.Check {
	// A nil store or engine stays a nil interface, not a typed nil, so
	// the checks can tell they are missing.
	var rows computerRows
	if st != nil {
		rows = st
	}
	var rt container.RuntimeEngine
	var img imageInspector
	if eng != nil {
		rt, img = eng, eng
	}
	return computerChecks(cfg, rows, rt, img, platform.IsMacOS())
}

func computerChecks(cfg *config.Config, rows computerRows, rt container.RuntimeEngine, img imageInspector, dockerDesktop bool) []doctor.Check {
	runtimes := make(map[string]string, len(cfg.Computers.Profiles))
	for name, p := range cfg.Computers.Profiles {
		runtimes[name] = p.Runtime
	}
	return []doctor.Check{
		desktopImageCheck(cfg),
		container.ComputerRuntimeCheck(rt, runtimes, dockerDesktop),
		computerImageCheck(cfg, rows, img),
		computerEgressCheck(cfg),
	}
}

// computerRows is what the computer checks read from the store.
type computerRows interface {
	PendingMigrations(ctx context.Context) (int, error)
	ListComputers(ctx context.Context, statuses ...string) ([]*store.ComputerRow, error)
}

// imageInspector is what the image check asks Docker (docker.Engine).
type imageInspector interface {
	Ping(ctx context.Context) error
	ImageDigest(ctx context.Context, ref string) (string, error)
}

// desktopImageCheck warns about profiles that still name the
// agent-browser image (ADR 0050). A desktop is a computer now, so the
// image runs as an ordinary agent image with its browser unused, for one
// release before it is retired (ADR 0053, settled question 3).
func desktopImageCheck(cfg *config.Config) doctor.Check {
	return doctor.Func("desktop images", func(context.Context) doctor.Result {
		var old []string
		for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
			if config.IsRetiredBrowserImage(cfg.Profiles[name].Image) {
				old = append(old, name)
			}
		}
		if len(old) > 0 {
			return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf(
				"profiles %s name the agent-browser image, which the next release retires: a desktop is now a computer, and the agent's container needs no browser; remove their image setting to run the agent base image (%s)",
				strings.Join(old, ", "), config.DefaultAgentImage)}
		}
		return doctor.Result{Severity: doctor.OK, Detail: "no profile names the agent-browser image"}
	})
}

// computerImageCheck reports computer images that cannot be verified
// (ADR 0053): computers.image, and the image each computer pinned at its
// first start, should be a registry digest, which can be checked against
// the release's signature and pulled again. An image built here has only
// its image id: it is a warning, and an error once it is gone, because a
// computer keeps its pin until a reset and cannot pull it back.
func computerImageCheck(cfg *config.Config, st computerRows, eng imageInspector) doctor.Check {
	return doctor.Func("computer images", func(ctx context.Context) doctor.Result {
		if len(cfg.Computers.Profiles) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no computer profiles"}
		}
		if eng == nil || eng.Ping(ctx) != nil {
			return doctor.Result{Severity: doctor.Skipped, Detail: "docker unreachable"}
		}
		ref := cfg.Computers.Image
		var local, gone []string
		var ok string
		switch d, err := eng.ImageDigest(ctx, ref); {
		case errors.Is(err, docker.ErrNotFound):
			ok = ref + " is not pulled yet; a computer pulls and pins it at its first start"
		case err != nil:
			return doctor.Result{Severity: doctor.Error, Detail: "computers.image " + ref + ": " + err.Error()}
		case !container.IsRepoDigest(d):
			local = append(local, fmt.Sprintf("computers.image %s (%s)", ref, d))
		default:
			ok = ref + " is " + d
		}
		var rows []*store.ComputerRow
		if st != nil {
			if n, err := st.PendingMigrations(ctx); err != nil || n > 0 {
				return doctor.Result{Severity: doctor.Skipped, Detail: "database migrations pending"}
			}
			var err error
			if rows, err = st.ListComputers(ctx); err != nil {
				return doctor.Result{Severity: doctor.Error, Detail: "cannot list computers: " + err.Error()}
			}
		}
		pinned := 0
		for _, c := range rows {
			switch {
			case c.Image == "":
			case container.IsRepoDigest(c.Image):
				pinned++
			default:
				name := fmt.Sprintf("computer %s of %s %s (%s)", c.ID, c.OwnerKind, c.OwnerID, c.Image)
				if _, err := eng.ImageDigest(ctx, c.Image); errors.Is(err, docker.ErrNotFound) {
					gone = append(gone, name)
				} else {
					local = append(local, name)
				}
			}
		}
		if len(gone) > 0 {
			return doctor.Result{Severity: doctor.Error, Detail: "these computers pinned an image built here that is gone, so they cannot start until they are reset (`icaro bot computer reset NAME --yes` for a bot's, which also wipes its browser profile): " +
				strings.Join(gone, ", ")}
		}
		if len(local) > 0 {
			return doctor.Result{Severity: doctor.Warning, Detail: fmt.Sprintf(
				"built here, with no registry digest to check against the release's signature: %s; set computers.image to the released image (%s) or one pushed to a registry, and reset those computers to pin it again",
				strings.Join(local, ", "), config.DefaultComputerImage)}
		}
		return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf("%s; %d computer(s) pinned by registry digest", ok, pinned)}
	})
}

// computerEgressCheck reports, as information, the computer profiles
// whose egress list holds "*": their browsers may open any public host
// (ADR 0053, settled question 1). Private, loopback and metadata
// addresses stay blocked.
func computerEgressCheck(cfg *config.Config) doctor.Check {
	return doctor.Func("computer egress", func(context.Context) doctor.Result {
		var open []string
		for _, name := range slices.Sorted(maps.Keys(cfg.Computers.Profiles)) {
			if slices.Contains(cfg.Computers.Profiles[name].Egress, netguard.AnyPublic) {
				open = append(open, name)
			}
		}
		if len(open) == 0 {
			return doctor.Result{Severity: doctor.OK, Detail: "no computer profile reaches every public host"}
		}
		return doctor.Result{Severity: doctor.OK, Detail: fmt.Sprintf(
			"computer profiles %s reach any public host (%q in their egress), so whatever their browsers open is untrusted input; private, loopback and metadata addresses stay blocked",
			strings.Join(open, ", "), netguard.AnyPublic)}
	})
}
