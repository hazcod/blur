package durable

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestGenericIndexCannotRollbackChronicleErasureState(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	hour := observationTimelineHourID(at)
	if err := s.DeleteChronicle(ctx, hour); err != nil {
		t.Fatal(err)
	}
	if err := s.advanceRollupEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ ns, id string }{
		{chronicleGenerationNS, "all"}, {chronicleGenerationNS, hour},
		{chronicleExplicitErasureNS, "all"}, {chronicleExplicitErasureNS, hour},
		{"chronicle-rollup-meta", "epoch"},
	} {
		t.Run(entry.ns+"/"+entry.id, func(t *testing.T) {
			if err := s.Update(ctx, func(tx *Tx) error { return tx.PutIndexRecord(entry.ns, entry.id, []byte("0")) }); err == nil {
				t.Fatal("reserved authority write accepted")
			}
		})
	}
	after, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil || before != after {
		t.Fatalf("receipt changed: before=%+v after=%+v err=%v", before, after, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		epoch, err := s.rollupEpochReader(r)
		if err == nil && epoch != 1 {
			t.Errorf("rollup epoch changed: %d", epoch)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { return tx.PutIndexRecord("extension-test", "value", []byte("ok")) }); err != nil {
		t.Fatalf("ordinary extension rejected: %v", err)
	}
}
