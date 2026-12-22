package durable

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"sync"
	"testing"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// Read the authenticated record directly so these tests exercise deletion
// intent even before a recovery reader begins consuming the new authority.
func explicitErasureRecord(t *testing.T, s *Store, id string) ([]byte, bool) {
	t.Helper()
	var value []byte
	var found bool
	err := s.view(context.Background(), func(r bolt.Reader) error {
		var err error
		value, found, err = s.readIndexValueReader(r, "chronicle-explicit-v1", id, 32)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return value, found
}

func explicitErasureEpoch(t *testing.T, s *Store, id string) uint64 {
	t.Helper()
	value, found := explicitErasureRecord(t, s, id)
	if !found {
		return 0
	}
	defer clear(value)
	var epoch uint64
	if json.Unmarshal(value, &epoch) != nil || epoch == 0 {
		t.Fatal("invalid explicit erasure epoch")
	}
	return epoch
}

func TestExplicitChronicleErasureRecordsIntentSeparatelyFromSourceCleanup(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	if err := s.view(ctx, func(r bolt.Reader) error {
		unknown, err := s.chronicleLegacyUnknownReader(r)
		if err == nil && unknown {
			t.Fatal("new store marked as legacy")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	row, source, _, other := followupDependencyFixture(t, s, true)
	if err := s.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, row.HourID); got != 0 {
		t.Fatalf("source erasure recorded explicit recap intent: %d", got)
	}
	if err := s.DeleteAllChronicleRollups(ctx); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 0 {
		t.Fatalf("rollup-only erasure recorded recap intent: %d", got)
	}
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, row.HourID); got != 1 {
		t.Fatalf("missing-hour explicit deletion recorded epoch %d, want 1", got)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated source was lost", found, err)
	}
	if got := explicitErasureEpoch(t, s, "hour:20261106T01Z"); got != 0 {
		t.Fatalf("unrelated hour changed: %d", got)
	}
}

func TestExplicitChronicleFastErasureCommitsIntentWithExistingRecap(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, other := followupDependencyFixture(t, s, true)
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, row.HourID); got != 1 {
		t.Fatalf("explicit deletion epoch = %d, want 1", got)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("recap remains after deletion", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated source was lost", found, err)
	}
}

func TestExplicitChronicleBulkIntentCountsRequestsButNotMaintenance(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 1 {
		t.Fatalf("bulk intent epoch = %d, want 1", got)
	}
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResumeChronicleErasure(ctx); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 2 {
		t.Fatalf("bulk requests and maintenance recorded epoch %d, want 2", got)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 3 {
		t.Fatalf("third bulk request recorded epoch %d, want 3", got)
	}
	if got := explicitErasureEpoch(t, s, row.HourID); got != 0 {
		t.Fatalf("bulk cleanup recorded a per-hour explicit deletion: %d", got)
	}
}

func TestExplicitChronicleBulkUpgradesPendingRollupErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	if err := s.beginChronicleErasure(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 0 {
		t.Fatalf("rollup-only intent recorded recap epoch %d", got)
	}
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := s.beginChronicleErasure(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 1 {
		t.Fatalf("upgraded bulk intent epoch = %d, want 1", got)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitChronicleConcurrentBulkRequestsAreCounted(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	const requests = 8
	start := make(chan struct{})
	errs := make(chan error, requests)
	var wg sync.WaitGroup
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- s.beginChronicleErasure(ctx, true)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := explicitErasureEpoch(t, s, "all"); got != requests {
		t.Fatalf("concurrent explicit requests recorded epoch %d, want %d", got, requests)
	}
	for {
		_, more, err := s.ResumeChronicleErasure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if got := explicitErasureEpoch(t, s, "all"); got != requests {
		t.Fatalf("maintenance changed epoch to %d", got)
	}
}

func TestExplicitChronicleExistingBulkJournalRejectsOverflowWithoutLosingIntent(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, func(tx *Tx) error {
		return tx.putIndexRecord("chronicle-explicit-v1", "all", mustJSON(uint64(math.MaxUint64)))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.beginChronicleErasure(ctx, true); !errors.Is(err, ErrCorrupt) {
		t.Fatal("overflowed existing bulk intent accepted", err)
	}
	if _, err := s.BeginChronicleGeneration(ctx, row.HourID); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("failed request lost the existing bulk journal", err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != math.MaxUint64 {
		t.Fatalf("failed request changed epoch to %d", got)
	}
	for {
		_, more, err := s.ResumeChronicleErasure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
}

func TestExplicitChronicleStagedIntentSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe8)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, other := followupDependencyFixture(t, s, true)
	if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal("staged erasure was not interrupted", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if got := explicitErasureEpoch(t, s, row.HourID); got != 1 {
		t.Fatalf("staged deletion epoch after reopen = %d, want 1", got)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("interrupted recap deletion did not finish", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated source was lost", found, err)
	}
}

func TestExplicitChronicleExistingJournalCountsOnlyExplicitRequests(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xea)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, _ := followupDependencyFixture(t, s, true)
	for i := 0; i < 2; i++ {
		if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
			t.Fatal("staged request was not interrupted", err)
		}
	}
	other := "hour:20261106T01Z"
	if err := s.deleteChronicleStaged(ctx, other, nil); !errors.Is(err, ErrDeletionPending) {
		t.Fatal("conflicting request did not preserve the existing journal", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if got := explicitErasureEpoch(t, s, row.HourID); got != 2 {
		t.Fatalf("explicit requests and recovery recorded epoch %d, want 2", got)
	}
	if got := explicitErasureEpoch(t, s, other); got != 0 {
		t.Fatalf("conflicting request recorded epoch %d", got)
	}
}

func TestExplicitChronicleExistingStagedJournalRejectsOverflowAndResumes(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xed)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal("staged erasure was not interrupted", err)
	}
	s.state.mu.Lock()
	err = s.updateLocked(ctx, func(tx *Tx) error {
		return tx.putIndexRecord("chronicle-explicit-v1", row.HourID, mustJSON(uint64(math.MaxUint64)))
	})
	s.state.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.deleteChronicleStaged(ctx, row.HourID, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatal("overflowed existing staged intent accepted", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("failed request lost the existing staged journal", found, err)
	}
	if got := explicitErasureEpoch(t, s, row.HourID); got != math.MaxUint64 {
		t.Fatalf("recovery changed epoch to %d", got)
	}
}

func TestExplicitChronicleCounterFailureRollsBackDeletion(t *testing.T) {
	for _, mode := range []string{"single-overflow", "single-corrupt", "bulk-overflow", "staged-missing-overflow"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			row, _, _, _ := followupDependencyFixture(t, s, true)
			id := row.HourID
			if mode == "bulk-overflow" {
				id = "all"
			}
			if mode == "staged-missing-overflow" {
				id = "hour:20261106T01Z"
			}
			value := mustJSON(uint64(math.MaxUint64))
			if mode == "single-corrupt" {
				value = []byte("not an epoch")
			}
			if err := s.Update(ctx, func(tx *Tx) error { return tx.putIndexRecord("chronicle-explicit-v1", id, value) }); err != nil {
				t.Fatal(err)
			}
			trackedHour := row.HourID
			if mode == "staged-missing-overflow" {
				trackedHour = id
			}
			before, err := s.BeginChronicleGeneration(ctx, trackedHour)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "bulk-overflow":
				err = s.DeleteAllChronicles(ctx)
			case "staged-missing-overflow":
				err = s.deleteChronicleStaged(ctx, id, nil)
			default:
				err = s.DeleteChronicle(ctx, id)
			}
			if !errors.Is(err, ErrCorrupt) {
				t.Fatal("invalid epoch did not reject deletion", err)
			}
			if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || !found {
				t.Fatal("failed deletion changed existing recap", found, err)
			}
			after, err := s.BeginChronicleGeneration(ctx, trackedHour)
			if err != nil || before != after {
				t.Fatal("failed deletion advanced generation", before, after, err)
			}
		})
	}
}

func TestExplicitChronicleMigrationMarksLegacyHistoryUnknown(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe9)
	fixture := writeProcessingSchemaVersion(t, path, key, 17)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
	if interrupted != nil || !errors.Is(err, ErrMigration) {
		t.Fatal("interrupted migration did not roll back", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("interrupted migration changed the existing store", err)
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if s.state.schemaVer < 18 {
		t.Fatalf("schema %d does not protect explicit deletion metadata", s.state.schemaVer)
	}
	var unknown bool
	if err := s.view(ctx, func(r bolt.Reader) error { var err error; unknown, err = s.chronicleLegacyUnknownReader(r); return err }); err != nil {
		t.Fatal(err)
	}
	if !unknown {
		t.Fatal("pre-upgrade deletion history was not marked unknown")
	}
	assertProcessingSchemaHistory(t, s, fixture)
	if err := s.Close(); err != nil {
		t.Fatal(err)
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
	if err := old.readIdentityWithSchemaLimit(ctx, 17); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatal("schema-17 reader accepted a store with new deletion authority", err)
	}
}

func TestExplicitChronicleLegacyPendingJournalRemainsUnknown(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xeb)
	writeSchemaVersionFixture(t, path, key, 17)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(ctx, 17); err != nil {
		t.Fatal(err)
	}
	row, _, _, other := followupDependencyFixture(t, old, true)
	journal := sourceErasure{SourceID: chronicleErasureSourceID(row.HourID), Phase: 17, RecapHour: row.HourID, RecapZone: "UTC"}
	if err := old.Update(ctx, func(tx *Tx) error {
		if err := tx.advanceChronicleGenerationEpoch(row.HourID); err != nil {
			return err
		}
		return tx.putIndexRecord(erasureNamespace, erasureJournalID, mustJSON(journal))
	}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if got := explicitErasureEpoch(t, s, row.HourID); got != 0 {
		t.Fatalf("legacy recovery invented explicit intent epoch %d", got)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		unknown, err := s.chronicleLegacyUnknownReader(r)
		if err == nil && !unknown {
			t.Fatal("legacy pending intent was treated as known")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("legacy pending deletion did not resume", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated source lost in legacy recovery", found, err)
	}
}

func TestExplicitChronicleLegacyBulkRecoveryAndNewRequest(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xec)
	writeSchemaVersionFixture(t, path, key, 17)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(ctx, 17); err != nil {
		t.Fatal(err)
	}
	row, _, _, _ := followupDependencyFixture(t, old, true)
	if err := old.Update(ctx, func(tx *Tx) error {
		if err := tx.advanceRollupEpoch(); err != nil {
			return err
		}
		if err := tx.advanceChronicleGenerationEpoch("all"); err != nil {
			return err
		}
		return tx.putIndexRecord("chronicle-rollup-meta", "erasing", mustJSON(chronicleErasure{Version: 1, Hours: true, Phase: "hours"}))
	}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if _, err := s.BeginChronicleGeneration(ctx, row.HourID); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("legacy bulk journal admitted generation", err)
	}
	if _, _, err := s.ResumeChronicleErasure(ctx); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 0 {
		t.Fatalf("legacy maintenance invented explicit epoch %d", got)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 1 {
		t.Fatalf("new explicit request recorded epoch %d, want 1", got)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		unknown, err := s.chronicleLegacyUnknownReader(r)
		if err == nil && !unknown {
			t.Fatal("legacy bulk history was treated as known")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
