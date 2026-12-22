package update

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectInstall(t *testing.T) {
	probe := func(existing []string, writable bool) Probe {
		return Probe{
			Exists: func(p string) bool {
				for _, e := range existing {
					if e == p {
						return true
					}
				}
				return false
			},
			Writable: func(string) bool { return writable },
		}
	}
	for _, tc := range []struct {
		name     string
		exe      string
		goos     string
		existing []string
		writable bool
		mode     string
		want     string // in Command or Reason
	}{
		{"windows", `C:\icaro\icaro.exe`, "windows", nil, true, ModeUnsupported, "Windows"},
		{"brew cellar", "/opt/homebrew/Cellar/icaro/1.0/bin/icaro", "darwin", nil, true, ModePackageManager, "brew upgrade"},
		{"brew cask", "/opt/homebrew/Caskroom/icaro/1.0/icaro", "darwin", nil, true, ModePackageManager, "brew upgrade"},
		{"deb", "/usr/bin/icaro", "linux", []string{dpkgList}, false, ModePackageManager, "apt"},
		{"rpm", "/usr/bin/icaro", "linux", nil, false, ModePackageManager, "dnf"},
		{"usr lib", "/usr/lib/icaro/icaro", "linux", nil, false, ModePackageManager, "dnf"},
		{"install.sh in /usr/bin", "/usr/bin/icaro", "linux", []string{"/usr/bin/" + MarkerFile}, true, ModeSelf, ""},
		{"install.sh", "/home/me/.local/bin/icaro", "linux", []string{"/home/me/.local/bin/" + MarkerFile}, true, ModeSelf, ""},
		{"go install", "/home/me/go/bin/icaro", "linux", nil, true, ModeSelf, ""},
		{"unwritable", "/opt/icaro/icaro", "linux", nil, false, ModeUnsupported, "cannot write /opt/icaro"},
		{"container image", "/usr/local/bin/icaro", "linux", []string{"/usr/local/bin/" + ContainerMarkerFile}, false, ModeUnsupported, "pull a newer image"},
		{"container image run as root", "/usr/local/bin/icaro", "linux", []string{"/usr/local/bin/" + ContainerMarkerFile}, true, ModeUnsupported, "recreate the container"},
		{"container marker wins over install.sh", "/usr/local/bin/icaro", "linux", []string{"/usr/local/bin/" + ContainerMarkerFile, "/usr/local/bin/" + MarkerFile}, true, ModeUnsupported, "container image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectInstall(tc.exe, tc.goos, probe(tc.existing, tc.writable))
			if got.Mode != tc.mode || !strings.Contains(got.Command+got.Reason, tc.want) {
				t.Fatalf("%+v", got)
			}
			if got.SelfInstall() != (tc.mode == ModeSelf) {
				t.Fatal("SelfInstall")
			}
		})
	}
}

func TestOSProbe(t *testing.T) {
	dir := t.TempDir()
	if !OSProbe.Writable(dir) || OSProbe.Writable(filepath.Join(dir, "missing")) {
		t.Fatal("writable")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the write check must leave nothing behind: %v", entries)
	}
	if !OSProbe.Exists(dir) || OSProbe.Exists(filepath.Join(dir, "missing")) {
		t.Fatal("exists")
	}
}

func TestClientUserAgent(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got <- r.Header.Get("User-Agent") }))
	defer srv.Close()
	if _, err := get(t.Context(), Client("v1.2.3", 0), srv.URL, 10); err != nil {
		t.Fatal(err)
	}
	if ua := <-got; ua != UserAgent("v1.2.3") || !strings.HasPrefix(ua, "icaro/v1.2.3 (") {
		t.Fatalf("user agent %q", ua)
	}
}
