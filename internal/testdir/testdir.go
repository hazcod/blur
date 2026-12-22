// Package testdir gives tests a folder the encrypted store accepts.
package testdir

import "testing"

// Private returns a new, empty folder that only the current user can use. It
// is removed when the test ends.
//
// The store refuses to open in any other kind of folder. t.TempDir does not
// promise one: on Unix its folder follows the umask, and on Windows it
// inherits the access rules of the folder above it.
func Private(t testing.TB) string {
	t.Helper()
	directory, err := private(t.TempDir())
	if err != nil {
		t.Fatalf("make a private test folder: %v", err)
	}
	return directory
}
