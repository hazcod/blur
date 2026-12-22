// Package testdir gives tests a folder the encrypted store accepts.
package testdir

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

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

// MakePrivate creates the folder at path so that only the current user can
// use it, the way the app creates its own data folder. The folder above it
// has to exist. On Windows a folder made with os.Mkdir does not qualify.
func MakePrivate(t testing.TB, path string) {
	t.Helper()
	if err := bolt.CreatePrivateDirectory(path); err != nil {
		t.Fatalf("make a private test folder: %v", err)
	}
}

// WriteFile creates the file at path, holding data, so that only the current
// user can use it, the way the app writes its own files. Tests use it to
// plant a file the app will open, such as a damaged database. On Windows the
// app refuses a file made with os.WriteFile before it looks inside.
func WriteFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := writePrivateFile(path, data); err != nil {
		t.Fatalf("write a private test file: %v", err)
	}
}

func writePrivateFile(path string, data []byte) error {
	file, temporary, err := bolt.CreatePrivateTempFile(filepath.Dir(path), ".testdir-")
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// A rename keeps the access rules the file was created with.
		err = os.Rename(temporary, path)
	}
	if err != nil {
		_ = os.Remove(temporary)
	}
	return err
}
