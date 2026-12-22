//go:build !unix && !windows

package testdir

// private has nothing to narrow where the store is not supported.
func private(directory string) (string, error) { return directory, nil }
