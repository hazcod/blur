package durable

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestChronicleErasureAdvancesAcquisitionAndRollupEpochs(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	hour := observationTimelineHourID(at)
	before, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChronicle(ctx, hour); err != nil {
		t.Fatal(err)
	}
	if err := s.advanceRollupEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil || after.Generation.Hour != before.Generation.Hour+1 || after.ExplicitHour != before.ExplicitHour+1 {
		t.Fatalf("erasure did not advance acquisition authority: before=%+v after=%+v err=%v", before, after, err)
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
}
