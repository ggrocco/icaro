package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"icaro/internal/config"
	"icaro/internal/container/docker"
	"icaro/internal/doctor"
	"icaro/internal/store"
)

// ComputerChecks is the CheckFactory form of the computer checks (ADR
// 0053), for the daemon and for `icaro doctor` without a daemon.
func ComputerChecks(_ context.Context, cfg *config.Config, _ *store.Store, _ *docker.Engine) []doctor.Check {
	return []doctor.Check{desktopImageCheck(cfg)}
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
