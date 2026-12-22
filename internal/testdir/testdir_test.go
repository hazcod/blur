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

func TestMakePrivateCreatesAFolderTheStoreOpensIn(t *testing.T) {
	directory := filepath.Join(testdir.Private(t), "data")
	testdir.MakePrivate(t, directory)
	// The store opens only in a folder that meets its policy.
	database, err := bolt.CreateNew(filepath.Join(directory, "memory.db"))
	if err != nil {
		t.Fatalf("the store refuses the folder: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWriteFileCreatesAFileTheStoreAccepts(t *testing.T) {
	path := filepath.Join(testdir.Private(t), "planted")
	testdir.WriteFile(t, path, []byte("planted bytes"))
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(file.Close)
	if err := bolt.ValidatePrivateFile(file); err != nil {
		t.Fatalf("the store refuses the file: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "planted bytes" {
		t.Fatalf("the file holds %q, %v", got, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("writing left other files behind: %v, %v", entries, err)
	}
}
