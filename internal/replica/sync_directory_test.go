package replica

import (
	"path/filepath"
	"runtime"
	"testing"
)

// Publishing a file ends by flushing the folder it was renamed into. That has
// to succeed on every platform, including Windows, which cannot flush a
// folder at all.
func TestSyncDirectoryAcceptsAFolderOnEveryPlatform(t *testing.T) {
	if err := syncDirectory(t.TempDir()); err != nil {
		t.Fatalf("flushing a folder failed: %v", err)
	}
}

func TestSyncDirectoryReportsAMissingFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no folder flush that could notice")
	}
	if err := syncDirectory(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("flushing a folder that does not exist succeeded")
	}
}
