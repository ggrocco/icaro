//go:build windows

package doctor

import "os"

// The daemon does not run on Windows (ADR 0039), so there are no home
// layers to check.
func osOwner(os.FileInfo, string) (int, bool) { return 0, false }
