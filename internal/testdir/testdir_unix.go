//go:build unix

package testdir

import "os"

// private narrows the folder itself, so the path a test sees stays the one
// t.TempDir chose.
func private(directory string) (string, error) {
	return directory, os.Chmod(directory, 0o700)
}
