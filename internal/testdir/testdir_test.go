package testdir_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"github.com/hazcod/blur/internal/testdir"
)

func TestPrivateFolderMeetsTheStorePolicy(t *testing.T) {
	directory := testdir.Private(t)
	// An existing folder is accepted only when it already meets the policy.
	if err := bolt.CreatePrivateDirectory(directory); err != nil {
		t.Fatalf("the store refuses the folder: %v", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the folder is not empty: %v, %v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "probe"), []byte("x"), 0o600); err != nil {
		t.Fatalf("the folder is not writable: %v", err)
	}
}

func TestPrivateFoldersAreDistinct(t *testing.T) {
	if first, second := testdir.Private(t), testdir.Private(t); first == second {
		t.Fatalf("two calls returned the same folder %q", first)
	}
}
