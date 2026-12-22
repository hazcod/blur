package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestConditionalChronicleErasureResumesCommittedIntentBeforeAdmission(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	source := putHistoricalHour(t, s, at)
	hour := "hour:" + at.Format("20060102T15Z")
	if err := s.deleteChronicleStaged(ctx, hour, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatalf("intent was not interrupted: %v", err)
	}
	checked, worked := false, false
	err := s.runChronicleStagedErasure(ctx, hour, nil, false, func(bolt.Reader) (bool, error) { checked = true; return false, nil }, &worked)
	if err != nil || !worked || checked {
		t.Fatalf("committed intent was not resumed before conditional admission: worked=%v checked=%v err=%v", worked, checked, err)
	}
	if _, found, err := s.GetChronicle(ctx, hour); err != nil || found {
		t.Fatalf("recap still present or store gated: %v %v", found, err)
	}
	if _, found, err := s.GetObservation(ctx, source); err != nil || !found {
		t.Fatalf("source lost: %v %v", found, err)
	}
}

func TestConditionalChronicleErasureDoesNotAdmitFreshOrUnrelatedIntent(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	putHistoricalHour(t, s, at)
	putHistoricalHour(t, s, at.Add(time.Hour))
	hour := "hour:" + at.Format("20060102T15Z")
	other := "hour:" + at.Add(time.Hour).Format("20060102T15Z")
	worked := false
	if err := s.runChronicleStagedErasure(ctx, hour, nil, false, func(bolt.Reader) (bool, error) { return false, nil }, &worked); err != nil || worked {
		t.Fatalf("fresh intent bypassed guard: %v %v", worked, err)
	}
	if _, found, err := s.GetChronicle(ctx, hour); err != nil || !found {
		t.Fatalf("fresh recap removed: %v %v", found, err)
	}
	if err := s.deleteChronicleStaged(ctx, other, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.runChronicleStagedErasure(ctx, hour, nil, false, func(bolt.Reader) (bool, error) { return false, nil }, &worked); !errors.Is(err, ErrDeletionPending) {
		t.Fatalf("different journal was ignored: %v", err)
	}
}

func TestDenseChronicleStaleHandoffResumesOnlyCommittedIntent(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	source := putHistoricalHour(t, s, at)
	hour := "hour:" + at.Format("20060102T15Z")
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	var epoch uint64
	if err := s.view(ctx, func(r bolt.Reader) error { var err error; epoch, err = s.rollupEpochReader(r); return err }); err != nil {
		t.Fatal(err)
	}
	stale := denseChronicleTarget{hour: hour, epoch: epoch + 1}
	if worked, err := s.resumeDenseChronicleTarget(ctx, stale); err != nil || worked {
		t.Fatalf("stale handoff started new work: %v %v", worked, err)
	}
	worked := false
	err := s.runChronicleStagedErasure(ctx, hour, func() error { return context.Canceled }, false, func(r bolt.Reader) (bool, error) {
		current, err := s.rollupEpochReader(r)
		return current == epoch, err
	}, &worked)
	if !errors.Is(err, context.Canceled) || !worked {
		t.Fatalf("could not interrupt real admitted journal: worked=%v err=%v", worked, err)
	}
	if worked, err := s.resumeDenseChronicleTarget(ctx, stale); err != nil || !worked {
		t.Fatalf("stale handoff stranded committed work: %v %v", worked, err)
	}
	if got := explicitErasureEpoch(t, s, hour); got != 0 {
		t.Fatalf("bulk handoff invented explicit hour erasure %d", got)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetObservation(ctx, source); err != nil || !found {
		t.Fatalf("source lost: %v %v", found, err)
	}
}

func TestInterruptedConditionalChronicleIntentRecoversAcrossReopen(t *testing.T) {
	ctx := context.Background()
	s, path, _ := rollupTestStore(t, 0xb6)
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	source := putHistoricalHour(t, s, at)
	hour := "hour:" + at.Format("20060102T15Z")
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	worked := false
	err := s.runChronicleStagedErasure(ctx, hour, func() error { return context.Canceled }, false, func(bolt.Reader) (bool, error) { return true, nil }, &worked)
	if !errors.Is(err, context.Canceled) || !worked {
		t.Fatalf("could not interrupt real admitted journal: %v %v", worked, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, durableTestKey(t, 0xb6), OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if _, found, err := s.GetObservation(ctx, source); err != nil || !found {
		t.Fatalf("reopen stranded source gate or lost source: %v %v", found, err)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetChronicle(ctx, hour); err != nil || found {
		t.Fatalf("recap survived completed recovery: %v %v", found, err)
	}
}
