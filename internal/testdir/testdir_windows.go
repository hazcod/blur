//go:build windows

package testdir

import (
	"path/filepath"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// private creates a folder inside the given one. Access rules on Windows are
// fixed when a folder is created, so the one t.TempDir made cannot be narrowed
// into what the store requires.
func private(directory string) (string, error) {
	directory = filepath.Join(directory, "private")
	return directory, bolt.CreatePrivateDirectory(directory)
}
