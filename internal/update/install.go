package update

import (
	"os"
	"path/filepath"
	"strings"
)

// Install modes (ADR 0060).
const (
	// ModeSelf: the daemon may replace its own binary.
	ModeSelf = "self"
	// ModePackageManager: a package manager owns the binary; Command says
	// how to update it.
	ModePackageManager = "package_manager"
	// ModeUnsupported: the binary cannot be replaced from here; Reason says
	// why.
	ModeUnsupported = "unsupported"
)

// MarkerFile is what install.sh writes next to the binary it installs.
const MarkerFile = ".icaro-install"

// ContainerMarkerFile is what the daemon image (the root Dockerfile, ADR
// 0062) puts next to its binary. That binary lives and dies with the
// container, so it is never replaced, even by a root user who could.
const ContainerMarkerFile = ".icaro-container"

// containerReason is what a daemon in a container tells the user to do.
const containerReason = "this daemon runs from a container image; pull a newer image and recreate the container"

// Install is how this binary was installed and whether it may update
// itself.
type Install struct {
	Mode    string `json:"mode"`
	Command string `json:"command,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// SelfInstall reports whether the daemon may replace the binary.
func (i Install) SelfInstall() bool { return i.Mode == ModeSelf }

// Probe is the filesystem as install detection sees it (faked in tests).
type Probe struct {
	// Exists reports whether a path exists.
	Exists func(path string) bool
	// Writable reports whether the daemon's user can create files in dir.
	Writable func(dir string) bool
}

// OSProbe looks at the real filesystem.
var OSProbe = Probe{Exists: exists, Writable: writable}

// dpkgList is where dpkg records the files of the icaro package.
const dpkgList = "/var/lib/dpkg/info/icaro.list"

// DetectInstall works out from the executable path how icaro was
// installed. A package manager's binary is never replaced; neither is
// one whose directory the daemon cannot write.
func DetectInstall(exe, goos string, p Probe) Install {
	if goos == "windows" {
		return Install{Mode: ModeUnsupported, Reason: "icaro does not update itself on Windows; replace the zip with a newer one"}
	}
	dir := filepath.Dir(exe)
	slash := filepath.ToSlash(exe)
	if p.Exists(filepath.Join(dir, ContainerMarkerFile)) {
		return Install{Mode: ModeUnsupported, Reason: containerReason}
	}
	// install.sh's marker wins: it may install into /usr/bin with --bin-dir.
	marked := p.Exists(filepath.Join(dir, MarkerFile))
	switch {
	case marked:
	case strings.Contains(slash, "/Cellar/") || strings.Contains(slash, "/Caskroom/"):
		return Install{Mode: ModePackageManager, Command: "brew upgrade --cask icaro"}
	case strings.HasPrefix(slash, "/usr/bin/") || strings.HasPrefix(slash, "/usr/lib/"):
		if p.Exists(dpkgList) {
			return Install{Mode: ModePackageManager, Command: "sudo apt update && sudo apt install --only-upgrade icaro"}
		}
		return Install{Mode: ModePackageManager, Command: "sudo dnf upgrade icaro"}
	}
	if !p.Writable(dir) {
		return Install{Mode: ModeUnsupported, Reason: "the daemon cannot write " + dir + "; run icaro update --yes as a user who can"}
	}
	return Install{Mode: ModeSelf}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".icaro-write-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}
