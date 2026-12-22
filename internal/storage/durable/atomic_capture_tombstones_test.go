package durable

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestCaptureTombstonePairRollsBackAndPreservesOrder(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xc1), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	// Place the pair across an encrypted change-log page boundary.
	for i := 0; i < 63; i++ {
		if err := s.RecordTombstone(ctx, Tombstone{SourceID: fmt.Sprintf("%064x", i+1), At: at}); err != nil {
			t.Fatal(err)
		}
	}
	parent, child := Tombstone{SourceID: fmt.Sprintf("%064x", 1000), At: at}, Tombstone{SourceID: fmt.Sprintf("%064x", 1001), At: at}
	failure := errors.New("injected failure after parent")
	if err := s.recordTombstonesWithHook(ctx, []Tombstone{parent, child}, func(i int) error {
		if i == 0 {
			return failure
		}
		return nil
	}); err == nil {
		t.Fatal("injected failure did not abort")
	}
	page, err := s.DeletionChanges(ctx, 63, 4)
	if err != nil || len(page.Changes) != 0 {
		t.Fatalf("partial pair escaped: %+v %v", page, err)
	}
	for _, id := range []string{parent.SourceID, child.SourceID} {
		covered, err := s.ObservationDeletionCovers(ctx, id, at)
		if err != nil || covered {
			t.Fatalf("partial cutoff %s: %v %v", id, covered, err)
		}
	}
	if err := s.RecordTombstones(ctx, []Tombstone{parent, child}); err != nil {
		t.Fatal(err)
	}
	page, err = s.DeletionChanges(ctx, 63, 4)
	if err != nil || len(page.Changes) != 2 || page.Changes[0].SourceID != parent.SourceID || page.Changes[1].SourceID != child.SourceID {
		t.Fatalf("pair order: %+v %v", page, err)
	}
}
