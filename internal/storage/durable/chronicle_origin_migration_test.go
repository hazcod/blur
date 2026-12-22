package durable

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func originMigrationLegacyCiphertext(t *testing.T, path string) ([]byte, bool) {
	t.Helper()
	db, err := bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(db.Close)
	var data []byte
	var found bool
	if err := db.View(context.Background(), func(r bolt.Reader) error {
		var err error
		data, found, err = r.Get(chronicleLegacyUnknownKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return data, found
}

func TestChronicleOriginSchema18UpgradePreservesIntentAndHistory(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "new-schema-18", true: "upgraded-schema-18"}[legacy], func(t *testing.T) {
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, 0x4a)
			fixture := writeProcessingSchemaVersion(t, path, key, 18)
			state, err := newStoreState(key, false)
			if err != nil {
				t.Fatal(err)
			}
			state.db, err = bolt.OpenExisting(path)
			if err != nil {
				t.Fatal(err)
			}
			old := &Store{state: state}
			if err := old.readIdentityWithSchemaLimit(ctx, 18); err != nil {
				t.Fatal(err)
			}
			if err := old.DeleteChronicle(ctx, "hour:20261129T12Z"); err != nil {
				t.Fatal(err)
			}
			if legacy {
				if err := old.Update(ctx, func(tx *Tx) error { tx.mu.Lock(); defer tx.mu.Unlock(); return tx.markChronicleLegacyUnknownLocked() }); err != nil {
					t.Fatal(err)
				}
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			payloads := processingSchemaPayloads(t, path)
			marker, markerFound := originMigrationLegacyCiphertext(t, path)
			interrupted, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
			if interrupted != nil || !errors.Is(err, ErrMigration) {
				t.Fatalf("migration was not interrupted: %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("interrupted migration changed store: %v", err)
			}
			s, err := OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal(err)
			}
			if s.state.schemaVer != OpenSchemaVersion {
				t.Fatalf("schema = %d", s.state.schemaVer)
			}
			assertProcessingSchemaHistory(t, s, fixture)
			if got := explicitErasureEpoch(t, s, "hour:20261129T12Z"); got != 1 {
				t.Fatalf("deletion epoch = %d", got)
			}
			if err := s.view(ctx, func(r bolt.Reader) error {
				unknown, err := s.chronicleLegacyUnknownReader(r)
				if err == nil && unknown != legacy {
					t.Fatalf("legacy marker = %v, want %v", unknown, legacy)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if got := processingSchemaPayloads(t, path); !reflect.DeepEqual(got, payloads) {
				t.Fatal("migration rewrote retained encrypted history or deletion counters")
			}
			gotMarker, gotMarkerFound := originMigrationLegacyCiphertext(t, path)
			if markerFound != gotMarkerFound || !bytes.Equal(marker, gotMarker) {
				t.Fatal("migration rewrote legacy intent marker")
			}
			state, err = newStoreState(key, false)
			if err != nil {
				t.Fatal(err)
			}
			state.db, err = bolt.OpenExisting(path)
			if err != nil {
				t.Fatal(err)
			}
			old = &Store{state: state}
			defer func(close func() error) { _ = close() }(old.Close)
			if err := old.readIdentityWithSchemaLimit(ctx, 18); !errors.Is(err, ErrUnsupportedSchema) {
				t.Fatalf("schema-18 reader accepted new format: %v", err)
			}
		})
	}
}

func TestCaptureChronicleOriginSchema19UpgradePreservesHistoryAndRejectsOldReaders(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x4b)
	fixture := writeProcessingSchemaVersion(t, path, key, 19)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	payloads := processingSchemaPayloads(t, path)
	interrupted, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
	if interrupted != nil || !errors.Is(err, ErrMigration) {
		t.Fatalf("interruption: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("interrupted migration modified store")
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if s.state.schemaVer != OpenSchemaVersion || OpenSchemaVersion < 20 {
		t.Fatalf("wrong schema: %d", s.state.schemaVer)
	}
	assertProcessingSchemaHistory(t, s, fixture)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := processingSchemaPayloads(t, path); !reflect.DeepEqual(got, payloads) {
		t.Fatal("retained history was rewritten")
	}
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	defer func(close func() error) { _ = close() }(old.Close)
	if err := old.readIdentityWithSchemaLimit(ctx, 19); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("schema-19 reader accepted store: %v", err)
	}
}
