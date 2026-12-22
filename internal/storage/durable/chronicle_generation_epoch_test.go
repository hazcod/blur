package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
)

func prepareGenerationFixture(t *testing.T, s *Store, row chronicle.Summary, receipt chronicle.GenerationReceipt) any {
	t.Helper()
	ctx := context.Background()
	var evidence []chronicle.Evidence
	for _, id := range row.DependencyIDs() {
		o, found, err := s.GetObservation(ctx, id)
		if err != nil || !found {
			t.Fatalf("source missing: %v", err)
		}
		e, err := chronicle.NewEvidence(o, row.Start.Add(time.Minute), 1)
		if err != nil {
			t.Fatal(err)
		}
		evidence = append(evidence, e)
	}
	_, proof, err := s.PrepareChronicleEvidence(ctx, receipt, evidence)
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func TestChronicleGenerationFenceBindsHourAndSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xd9)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, _ := followupDependencyFixture(t, s, true)
	receipt, err := s.BeginChronicleGeneration(ctx, row.HourID)
	if err != nil {
		t.Fatal(err)
	}
	proof := prepareGenerationFixture(t, s, row, receipt)
	other := row
	other.Start = other.Start.Add(time.Hour)
	other.End = other.Start.Add(time.Hour)
	other.HourID = "hour:" + other.Start.Format("20060102T15Z")
	if err := s.PutPreparedChronicle(ctx, other, receipt, proof); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("receipt accepted for different hour", err)
	}
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if err := s.PutPreparedChronicle(ctx, row, receipt, proof); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("old receipt accepted after reopen", err)
	}
	if err := publishChronicleAfterFreshVisits(ctx, s, row); err != nil {
		t.Fatal("fresh job was rejected", err)
	}
}

func TestChronicleMissingHourHandoffStillFencesGeneration(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	hour := "hour:20261106T10Z"
	before, err := s.BeginChronicleGeneration(ctx, hour)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the first Update seeing a gate that is gone before staged
	// admission obtains the exclusive lock, with no recap yet published.
	s.state.deletionPending.Store(true)
	if err := s.DeleteChronicle(ctx, hour); err != nil {
		t.Fatal(err)
	}
	after, err := s.BeginChronicleGeneration(ctx, hour)
	if err != nil {
		t.Fatal(err)
	}
	if after.Hour != before.Hour+1 || after.Global != before.Global {
		t.Fatal("missing-hour deletion failed to fence queued generation", before, after)
	}
}

func TestChronicleGenerationCannotStartDuringBulkErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginChronicleGeneration(ctx, "hour:20261106T10Z"); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("admitted generation during erase", err)
	}
}

func TestChronicleGenerationFenceSurvivesInterruptedDenseErasure(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xda)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, dates, other, answer := seedDenseChronicle(t, s)
	receipt, err := s.BeginChronicleGeneration(ctx, row.HourID)
	if err != nil {
		t.Fatal(err)
	}
	proof := prepareGenerationFixture(t, s, row, receipt)
	if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if err := s.PutPreparedChronicle(ctx, row, receipt, proof); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("stale generation survived staged crash", err)
	}
	checkDenseChronicleRemoved(t, s, row, dates, other, answer)
}

func TestChronicleGenerationEpochRollsBackWithFailedErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	before, err := s.BeginChronicleGeneration(ctx, row.HourID)
	if err != nil {
		t.Fatal(err)
	}
	day := row.Start.UTC().Format("2006-01-02")
	if err := s.Update(ctx, func(tx *Tx) error { return tx.deleteKnowledgeRecord(chronicleDayNS, day) }); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChronicle(ctx, row.HourID); !errors.Is(err, ErrCorrupt) {
		t.Fatal("corrupt erase unexpectedly succeeded", err)
	}
	after, err := s.BeginChronicleGeneration(ctx, row.HourID)
	if err != nil || after != before {
		t.Fatal("failed erasure changed generation receipt", before, after, err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || !found {
		t.Fatal("failed erasure removed recap", found, err)
	}
}
