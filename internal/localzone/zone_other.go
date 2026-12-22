//go:build !windows

package localzone

import "time"

// systemName has nothing to add here: macOS and Linux name their zone through
// the zoneinfo symlink.
func systemName(time.Time) string { return "" }
