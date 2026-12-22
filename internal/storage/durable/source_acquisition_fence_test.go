package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
)

func TestSourceAcquisitionFenceRejectsOldActivityAfterRecapture(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("reader.app", "", "Synthetic old pending interval", 512)
	if err != nil {
		t.Fatal(err)
	}
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no acquisition fence")
	}
	oldCtx := capture.WithSourceAcquisitionFence(ctx, fence)
	if err := s.PutObservationAt(oldCtx, source, at); err != nil {
		t.Fatal(err)
	}
	old := activity.Segment{ID: "old-pending", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second), AppID: source.AppID(), SourceIDs: []string{source.ContentID()}}
	if err := s.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	fresh, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no post-deletion fence")
	}
	freshCtx := capture.WithSourceAcquisitionFence(ctx, fresh)
	if err := s.PutObservationAt(freshCtx, source, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.StageActivitySegment(oldCtx, old); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("stale pending activity was not rejected: %v", err)
	}
	old.ID = "fresh-pending"
	old.WallStart = at.Add(time.Hour)
	old.WallEnd = old.WallStart.Add(time.Second)
	if err := s.StageActivitySegment(freshCtx, old); err != nil {
		t.Fatalf("fresh activity was rejected: %v", err)
	}
}

func TestSourceAcquisitionFenceRejectsCommittedErasureAndAllowsNewRead(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	old, _ := capture.SanitizeObservation("reader.app", "example.test", "Private synthetic observation", 512)
	if err := s.PutObservation(ctx, old); err != nil {
		t.Fatal(err)
	}
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no initial acquisition fence")
	}
	if err := s.DeleteObservationRecord(ctx, old.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(capture.WithSourceAcquisitionFence(ctx, fence), old, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("stale capture was not rejected: %v", err)
	}
	if _, found, err := s.GetObservation(ctx, old.ContentID()); err != nil || found {
		t.Fatalf("old source restored: %v %v", found, err)
	}
	fresh, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no post-erasure fence")
	}
	if err := s.PutObservationAt(capture.WithSourceAcquisitionFence(ctx, fresh), old, time.Now().UTC()); err != nil {
		t.Fatalf("new read rejected: %v", err)
	}
}

func TestSourceAcquisitionFenceIsStoreInstanceBoundAndFailsClosedDuringErasure(t *testing.T) {
	ctx := context.Background()
	a, b := openReplicaTestStore(t), openReplicaTestStore(t)
	fence, ok := a.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("initial fence unavailable")
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic foreign store fence", 512)
	if err := b.PutObservationAt(capture.WithSourceAcquisitionFence(ctx, fence), o, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("foreign fence accepted: %v", err)
	}
	a.state.deletionPending.Store(true)
	if _, ok := a.TrySourceAcquisitionFence(); ok {
		t.Fatal("fence issued during erasure")
	}
	a.state.deletionPending.Store(false)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.TrySourceAcquisitionFence(); ok {
		t.Fatal("closed store issued a fence")
	}
}

func TestSourceAcquisitionFenceRollbackAndAbsentDeletion(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic erasure rollback", 512)
	if err := s.PutObservation(ctx, o); err != nil {
		t.Fatal(err)
	}
	fence, _ := s.TrySourceAcquisitionFence()
	rollback := errors.New("synthetic rollback")
	if err := s.Update(ctx, func(tx *Tx) error {
		if err := tx.deleteObservationRecord(o.ContentID()); err != nil {
			return err
		}
		return rollback
	}); err == nil {
		t.Fatal("rollback unexpectedly succeeded")
	}
	if !fence.Matches(s.state.sourceAcquisitionDomain, s.state.sourceAcquisitionEpoch.Load()) {
		t.Fatal("rolled-back deletion invalidated acquisition")
	}
	absent, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic absent source", 512)
	if err := s.DeleteObservationRecord(ctx, absent.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(capture.WithSourceAcquisitionFence(ctx, fence), absent, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("absent source deletion did not fence: %v", err)
	}
}

func TestSourceAcquisitionFenceRejectsInterruptedStagedErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic staged source erasure", 512)
	if err := s.PutObservation(ctx, o); err != nil {
		t.Fatal(err)
	}
	fence, _ := s.TrySourceAcquisitionFence()
	err := s.deleteSourceStaged(ctx, o.ContentID(), func() error {
		if _, ok := s.TrySourceAcquisitionFence(); ok {
			t.Error("fence issued during staged deletion")
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stage did not interrupt: %v", err)
	}
	if _, ok := s.TrySourceAcquisitionFence(); ok {
		t.Fatal("fence issued for pending deletion")
	}
	if err := s.RecoverSourceDeletion(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(capture.WithSourceAcquisitionFence(ctx, fence), o, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("staged erasure did not invalidate fence: %v", err)
	}
}

func TestSourceAcquisitionFenceExhaustionFailsClosed(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	s.state.sourceAcquisitionEpoch.Store(^uint64(0))
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("last epoch unavailable")
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic overflow erasure", 512)
	if err := s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.TrySourceAcquisitionFence(); ok {
		t.Fatal("wrapped epoch issued new fence")
	}
	if err := s.PutObservationAt(capture.WithSourceAcquisitionFence(ctx, fence), o, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("last epoch still accepted: %v", err)
	}
}

func TestSourceAcquisitionBulkErasureOverlapsAndReleases(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	before, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("initial fence unavailable")
	}
	releaseFirst, err := s.BeginSourceAcquisitionErasure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	releaseSecond, err := s.BeginSourceAcquisitionErasure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic bulk overlap", 512)
	if _, ok := s.TrySourceAcquisitionFence(); ok {
		t.Fatal("fence issued during overlapping erasures")
	}
	oldCtx := capture.WithSourceAcquisitionFence(ctx, before)
	if err := s.PutObservationAt(oldCtx, o, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("old write admitted: %v", err)
	}
	// Exercise the transaction-side gate independently of the epoch check.
	// A caller that raced admission must not write while a bulk pass is active.
	current := s.state.sourceAcquisitionDomain.Fence(s.state.sourceAcquisitionEpoch.Load())
	s.state.mu.RLock()
	err = s.updateLocked(capture.WithSourceAcquisitionFence(ctx, current), func(*Tx) error {
		t.Error("transaction callback ran under the bulk gate")
		return nil
	})
	s.state.mu.RUnlock()
	if !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("bulk gate admitted current-epoch write: %v", err)
	}
	releaseFirst()
	releaseFirst()
	if _, ok := s.TrySourceAcquisitionFence(); ok {
		t.Fatal("first release opened gate while another erasure active")
	}
	releaseSecond()
	if _, ok := s.TrySourceAcquisitionFence(); !ok {
		t.Fatal("gate remained closed after final release")
	}
	if err := s.PutObservationAt(oldCtx, o, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("pre-erasure fence revived: %v", err)
	}
}

func TestSourceAcquisitionBulkErasureCancelledStartLeavesGateOpen(t *testing.T) {
	s := openReplicaTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.BeginSourceAcquisitionErasure(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled start: %v", err)
	}
	if _, ok := s.TrySourceAcquisitionFence(); !ok {
		t.Fatal("cancelled start closed gate")
	}
}

func TestSourceAcquisitionBulkErasureCancellationWhileWaitingForPublication(t *testing.T) {
	s := openReplicaTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	s.state.publicationMu.Lock()
	done := make(chan error, 1)
	go func() {
		release, err := s.BeginSourceAcquisitionErasure(ctx)
		if release != nil {
			release()
		}
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for s.state.sourceAcquisitionBulkIntent.Load() == 0 {
		if time.Now().After(deadline) {
			s.state.publicationMu.Unlock()
			t.Fatal("erasure did not begin waiting")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait returned %v", err)
		}
	case <-time.After(time.Second):
		s.state.publicationMu.Unlock()
		t.Fatal("cancellation did not interrupt publication wait")
	}
	s.state.publicationMu.Unlock()
	if _, ok := s.TrySourceAcquisitionFence(); !ok {
		t.Fatal("cancelled wait left acquisition blocked")
	}
}

func TestAcquiredActivityWaitsForOrdinaryStoreContention(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("could not acquire source fence")
	}
	locked, release := make(chan struct{}), make(chan struct{})
	updateDone := make(chan error, 1)
	go func() { updateDone <- s.Update(ctx, func(*Tx) error { close(locked); <-release; return nil }) }()
	<-locked
	engine := activity.New(activity.Config{})
	applied := make(chan error, 1)
	go func() {
		_, err := s.TryApplyAcquiredActivity(capture.WithSourceAcquisitionFence(ctx, fence), engine, activity.Event{Kind: activity.Seen, Monotonic: 1, Wall: time.Now(), AppID: "reader.app"})
		applied <- err
	}()
	select {
	case err := <-applied:
		close(release)
		t.Fatalf("ordinary contention rejected capture: %v (the holding update ended with %v)", err, <-updateDone)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-updateDone; err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
}

func TestAcquiredActivityContentionHonorsCancellation(t *testing.T) {
	s := openReplicaTestStore(t)
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("could not acquire source fence")
	}
	locked, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.Update(context.Background(), func(*Tx) error { close(locked); <-release; return nil })
	}()
	<-locked
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.TryApplyAcquiredActivity(capture.WithSourceAcquisitionFence(ctx, fence), activity.New(activity.Config{}), activity.Event{Kind: activity.Seen, Monotonic: 1, Wall: time.Now(), AppID: "reader.app"})
	close(release)
	if updateErr := <-done; updateErr != nil {
		t.Fatal(updateErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled admission = %v", err)
	}
}
