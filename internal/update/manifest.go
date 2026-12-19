package update

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Manifest is a release's release.json (ADR 0060). It is listed in the
// signed checksums.txt, so it is as trusted as the binary.
type Manifest struct {
	Version string `json:"version"`
	// RequiresManual marks a release a daemon must not install by
	// itself, e.g. one whose migration cannot be rolled back: it is only
	// notified.
	RequiresManual bool `json:"requires_manual"`
}

// manifest reads release.json when checksums.txt lists it. A release
// without one gets the zero manifest with rel's version. A listed file
// that does not match its checksum, does not parse, or names another
// version is an error: the release is not installed.
func (u *Updater) manifest(ctx context.Context, rel Release, table map[string]string) (Manifest, error) {
	if _, ok := table[ManifestFile]; !ok {
		return Manifest{Version: rel.Version}, nil
	}
	data, err := u.fetch(ctx, rel, ManifestFile, 64<<10)
	if err != nil {
		return Manifest{}, err
	}
	if err := VerifyChecksum(table, ManifestFile, data); err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	if strings.TrimPrefix(m.Version, "v") != strings.TrimPrefix(rel.Version, "v") {
		return Manifest{}, fmt.Errorf("%s names version %q, not %s", ManifestFile, m.Version, rel.Version)
	}
	m.Version = rel.Version
	return m, nil
}
