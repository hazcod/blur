package durable

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

type originWarmBudgetWriter struct {
	bolt.Writer
	warmBudget bool
}

func (w *originWarmBudgetWriter) Get(key []byte) ([]byte, bool, error) {
	data, found, err := w.Writer.Get(key)
	if errors.Is(err, bolt.ErrBudget) {
		w.warmBudget = true
	}
	return data, found, err
}

type originCacheReader interface {
	TryChronicleAcquisition(time.Time) (chronicle.AcquisitionReceipt, bool)
}

func TestChronicleOriginCachePreparesFirstVisitAcrossHourBoundary(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	if _, ok := s.tryChronicleAcquisitionAt(at, at.Add(-time.Nanosecond)); ok {
		t.Fatal("future receipt exposed before the hour")
	}
	receipt, ok := s.tryChronicleAcquisitionAt(at, at)
	if !ok || !receipt.NotBefore.Equal(at) {
		t.Fatalf("no next-hour authority: %+v %v", receipt, ok)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "First new visit in the next hour", 512)
	eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt)
	if err != nil || !eligible {
		t.Fatalf("first next-hour visit lost authority: %v %v", eligible, err)
	}
	if _, ok := s.tryChronicleAcquisitionAt(at.Add(time.Hour), at.Add(time.Hour)); ok {
		t.Fatal("unprepared later hour was authorized")
	}
}

func TestChronicleOriginPreparedFutureVisitCannotBypassDeletion(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	stale, ok := s.tryChronicleAcquisitionAt(at, at)
	if !ok {
		t.Fatal("missing prepared future receipt")
	}
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(at)); err != nil {
		t.Fatal(err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "A stale future visit after deletion", 512)
	eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, stale)
	if err != nil || eligible {
		t.Fatalf("stale future receipt granted authority: %v %v", eligible, err)
	}
	fresh, ok := s.tryChronicleAcquisitionAt(at, at)
	if !ok || fresh.ExplicitHour != stale.ExplicitHour+1 {
		t.Fatalf("future authority not refreshed: %+v %v", fresh, ok)
	}
	other, _ := capture.SanitizeObservation("reader.app", "example.test", "A fresh future visit after deletion", 512)
	eligible, err = s.PutObservationAtWithChronicleOrigin(ctx, other, at.Add(time.Second), fresh)
	if err != nil || !eligible {
		t.Fatalf("fresh future receipt rejected: %v %v", eligible, err)
	}
}

func TestChronicleOriginCacheMaintenanceAdvancesAcrossHoursAndPrefersNewest(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	next := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	old, ok := s.tryChronicleAcquisitionAt(next, next)
	if !ok {
		t.Fatal("initial future receipt missing")
	}
	if !s.warmChronicleAcquisitionAt(ctx, next.Add(time.Minute)) {
		t.Fatal("next-hour maintenance did not advance")
	}
	current, ok := s.tryChronicleAcquisitionAt(next.Add(time.Minute), next.Add(time.Minute))
	if !ok || !current.NotBefore.Equal(next.Add(time.Minute)) {
		t.Fatalf("older future receipt displaced newer current receipt: %+v", current)
	}
	future, ok := s.tryChronicleAcquisitionAt(next.Add(time.Hour), next.Add(time.Hour))
	if !ok || !future.NotBefore.Equal(next.Add(time.Hour)) {
		t.Fatalf("following hour not prewarmed: %+v", future)
	}
	staleSeq := s.state.chronicleOriginSequence.Load() - 1
	s.publishChronicleAcquisitionNext(old, staleSeq)
	after, ok := s.tryChronicleAcquisitionAt(next.Add(time.Hour), next.Add(time.Hour))
	if !ok || after != future {
		t.Fatal("delayed older future publication displaced newer receipt")
	}
}

func TestChronicleOriginCacheAllowsFirstCaptureAfterRecapErasure(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(map[bool]string{false: "hour", true: "all"}[bulk], func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			before, ok := s.TryChronicleAcquisition(time.Now().UTC())
			if !ok {
				t.Fatal("initial cache unavailable")
			}
			var err error
			if bulk {
				err = s.DeleteAllChronicles(ctx)
			} else {
				err = s.DeleteChronicle(ctx, before.Generation.HourID)
			}
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			after, ok := s.TryChronicleAcquisition(at)
			if !ok {
				t.Fatal("cache unavailable after completed erasure")
			}
			o, _ := capture.SanitizeObservation("reader.app", "example.com", "First genuinely new visit after a deleted recap", 512)
			eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, after)
			if err != nil || !eligible {
				t.Fatalf("first post-erasure capture lost authority: eligible=%v err=%v before=%+v after=%+v", eligible, err, before, after)
			}
		})
	}
}

func TestChronicleOriginCacheRefreshesAfterResumedBulkErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		_, more, err := s.ResumeChronicleErasure(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			at := time.Now().UTC()
			receipt, ok := s.TryChronicleAcquisition(at)
			if !ok {
				t.Fatal("no receipt after resumed erasure")
			}
			o, _ := capture.SanitizeObservation("reader.app", "example.com", "A new visit after resumed bulk erasure", 512)
			eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt)
			if err != nil || !eligible {
				t.Fatalf("resumed erasure left stale authority: %v %v", eligible, err)
			}
			return
		}
	}
	t.Fatal("bulk erasure did not finish")
}

func TestChronicleOriginCacheRefreshesAfterRollupMaintenanceErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := s.PrepareChronicleRollupWork(ctx, "UTC"); err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC()
		if _, err := s.BeginChronicleAcquisition(ctx, at); err != nil {
			continue
		}
		receipt, ok := s.TryChronicleAcquisition(at)
		if !ok {
			t.Fatal("cache unavailable after maintenance erasure")
		}
		o, _ := capture.SanitizeObservation("reader.app", "example.com", "A new visit after rollup maintenance erased recaps", 512)
		eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt)
		if err != nil || !eligible {
			t.Fatalf("maintenance left stale authority: %v %v", eligible, err)
		}
		return
	}
	t.Fatal("maintenance did not finish bulk erasure")
}

func TestChronicleOriginCacheRefreshesAfterInterruptedHourRecovery(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Now().UTC()
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Recap source for interrupted deletion", 512)
	if err := s.PutObservationAt(ctx, o, at); err != nil {
		t.Fatal(err)
	}
	start := at.Truncate(time.Hour)
	summary := chronicle.Summary{HourID: observationTimelineHourID(start), Start: start, End: start.Add(time.Hour), Text: "Synthetic recap", SourceIDs: []string{o.ContentID()}}
	if err := s.PutChronicle(ctx, summary); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteChronicleStaged(ctx, summary.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatalf("erasure did not interrupt: %v", err)
	}
	if err := s.RecoverSourceDeletion(ctx); err != nil {
		t.Fatal(err)
	}
	at = time.Now().UTC()
	receipt, ok := s.TryChronicleAcquisition(at)
	if !ok {
		t.Fatal("cache unavailable after recovered erasure")
	}
	newSource, _ := capture.SanitizeObservation("reader.app", "example.com", "Fresh visit after recovered deletion", 512)
	eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, newSource, at, receipt)
	if err != nil || !eligible {
		t.Fatalf("recovery left stale authority: %v %v", eligible, err)
	}
}

func TestChronicleOriginCacheConcurrentErasureAndRefresh(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	initial, ok := s.TryChronicleAcquisition(time.Now().UTC())
	if !ok {
		t.Fatal("initial cache unavailable")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s.warmChronicleAcquisition(ctx)
		}()
	}
	close(start)
	if err := s.DeleteChronicle(ctx, initial.Generation.HourID); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	// A contended best-effort attempt may legitimately have skipped. Once
	// competing work has drained, a new attempt must publish current epochs.
	s.warmChronicleAcquisition(ctx)
	at := time.Now().UTC()
	got, ok := s.TryChronicleAcquisition(at)
	want, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil || !ok || got.Generation != want.Generation || got.ExplicitHour != want.ExplicitHour || got.ExplicitGlobal != want.ExplicitGlobal {
		t.Fatalf("concurrent older refresh replaced current authority: got=%+v want=%+v ok=%v err=%v", got, want, ok, err)
	}
}

func TestChronicleOriginRefreshDoesNotWaitForStoreLocks(t *testing.T) {
	for _, lock := range []string{"state", "publication"} {
		t.Run(lock, func(t *testing.T) {
			s := openReplicaTestStore(t)
			if lock == "state" {
				s.state.mu.Lock()
			} else {
				s.state.publicationMu.Lock()
			}
			done := make(chan struct{})
			go func() { s.warmChronicleAcquisition(context.Background()); close(done) }()
			select {
			case <-done:
				if lock == "state" {
					s.state.mu.Unlock()
				} else {
					s.state.publicationMu.Unlock()
				}
			case <-time.After(time.Second):
				if lock == "state" {
					s.state.mu.Unlock()
				} else {
					s.state.publicationMu.Unlock()
				}
				<-done
				t.Fatal("optional refresh waited for a held store lock")
			}
		})
	}
}

func TestChronicleOriginCacheWarmsWithoutReadOnCapture(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	reader, ok := any(s).(originCacheReader)
	if !ok {
		t.Fatal("no nonblocking acquisition cache")
	}
	at := time.Now().UTC()
	receipt, ok := reader.TryChronicleAcquisition(at)
	if !ok || receipt.Generation.HourID != observationTimelineHourID(at) {
		t.Fatalf("open did not warm current hour: %+v %v", receipt, ok)
	}
	if _, ok := reader.TryChronicleAcquisition(at.Add(2 * time.Hour)); ok {
		t.Fatal("cache accepted unprepared hour")
	}
	if err := s.DeleteChronicle(ctx, receipt.Generation.HourID); err != nil {
		t.Fatal(err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "The first visit after deletion", 512)
	if eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, time.Now().UTC(), receipt); err != nil || eligible {
		t.Fatalf("stale cache visit: %v %v", eligible, err)
	}
	fresh, ok := reader.TryChronicleAcquisition(time.Now().UTC())
	if !ok || fresh.ExplicitHour != receipt.ExplicitHour+1 {
		t.Fatalf("source write did not refresh stale cache: %+v %v", fresh, ok)
	}
	other, _ := capture.SanitizeObservation("reader.app", "example.com", "A later real visit", 512)
	if eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, other, time.Now().UTC(), fresh); err != nil || !eligible {
		t.Fatalf("fresh cache visit: %v %v", eligible, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := reader.TryChronicleAcquisition(time.Now().UTC()); ok {
		t.Fatal("closed store retained acquisition cache")
	}
}

func TestChronicleOriginCacheDoesNotWaitForStoreLock(t *testing.T) {
	s := openReplicaTestStore(t)
	now := time.Now().UTC()
	s.state.mu.Lock()
	result := make(chan bool, 1)
	go func() { _, ok := s.TryChronicleAcquisition(now); result <- ok }()
	select {
	case ok := <-result:
		s.state.mu.Unlock()
		if !ok {
			t.Fatal("warm cache unexpectedly unavailable")
		}
	case <-time.After(time.Second):
		s.state.mu.Unlock()
		t.Fatal("cache lookup waited for store lock")
	}
}

func TestChronicleOriginCacheOrdersByTransactionNotWallClock(t *testing.T) {
	s := openReplicaTestStore(t)
	now := time.Now().UTC()
	base, ok := s.TryChronicleAcquisition(now)
	if !ok {
		t.Fatal("cache unavailable")
	}
	older, newer := base, base
	older.ExplicitHour = 2
	newer.ExplicitHour = 3
	newer.NotBefore = older.NotBefore.Add(-time.Second)
	olderSequence := s.state.chronicleOriginSequence.Add(1)
	newerSequence := s.state.chronicleOriginSequence.Add(1)
	s.publishChronicleAcquisition(newer, newerSequence)
	s.publishChronicleAcquisition(older, olderSequence)
	got, ok := s.TryChronicleAcquisition(now)
	if !ok || got.ExplicitHour != 3 {
		t.Fatalf("older transaction overwrote newer receipt after clock rollback: %+v %v", got, ok)
	}
	older.NotBefore = newer.NotBefore
	s.publishChronicleAcquisition(older, olderSequence)
	got, ok = s.TryChronicleAcquisition(now)
	if !ok || got.ExplicitHour != 3 {
		t.Fatalf("identical timestamps lost commit ordering: %+v %v", got, ok)
	}
}

func TestChronicleOriginCacheDoesNotSurviveConcurrentClose(t *testing.T) {
	s := openReplicaTestStore(t)
	receipt, ok := s.TryChronicleAcquisition(time.Now().UTC())
	if !ok {
		t.Fatal("cache unavailable")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s.publishChronicleAcquisition(receipt, s.state.chronicleOriginSequence.Add(1))
			s.publishChronicleAcquisitionNext(receipt, s.state.chronicleOriginSequence.Add(1))
		}()
	}
	close(start)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if s.state.chronicleOriginCache.Load() != nil || s.state.chronicleOriginNext.Load() != nil {
		t.Fatal("closed store retained a concurrently published cache")
	}
	if _, ok := s.TryChronicleAcquisition(time.Now().UTC()); ok {
		t.Fatal("closed store returned a cached receipt")
	}
}

func TestChronicleOriginColdCacheDoesNotLoseCaptureOnCorruptWarmup(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	s.state.chronicleOriginCache.Store(nil)
	now := time.Now().UTC()
	if err := s.Update(ctx, func(tx *Tx) error {
		return tx.putReservedIndexRecord(chronicleExplicitErasureNS, observationTimelineHourID(now), []byte("invalid"))
	}); err != nil {
		t.Fatal(err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Capture survives optional cache error", 512)
	if ok, err := s.PutObservationAtWithChronicleOrigin(ctx, o, now, chronicle.AcquisitionReceipt{}); err != nil || ok {
		t.Fatalf("optional warmup stopped capture: %v %v", ok, err)
	}
	if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("source missing after failed warmup: %v %v", found, err)
	}
	if _, found := s.TryChronicleAcquisition(time.Now().UTC()); found {
		t.Fatal("corrupt warmup published a receipt")
	}
}

func TestChronicleOriginWarmupPhysicalBudgetRetriesSourceOnly(t *testing.T) {
	// Find the real physical operation boundary for this source and manifest,
	// then leave one fewer operation than the five warmup reads require. This
	// deliberately exercises bbolt's sticky budget failure, not a fake error.
	probe := func(extraReads int) (bool, bool) {
		s := openReplicaTestStore(t)
		ctx := context.Background()
		at := time.Now().UTC()
		o, _ := capture.SanitizeObservation("reader.app", "example.com", "Capture near the physical transaction limit", 512)
		receipt, err := s.BeginChronicleAcquisition(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		prior := s.state.chronicleOriginCache.Load()
		var wrapped *originWarmBudgetWriter
		eligible, err := s.saveObservationWithOriginWriter(ctx, o, at, receipt, true, func(tx *Tx, id string, at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
			ok, err := tx.recordChronicleOrigin(id, at, receipt)
			if err != nil || !ok {
				return ok, err
			}
			for i := 0; i < extraReads; i++ {
				if _, err := tx.writer.Has([]byte("origin-budget-probe")); err != nil {
					return false, mapStorePhysicalError(err)
				}
			}
			wrapped = &originWarmBudgetWriter{Writer: tx.writer}
			tx.writer = wrapped
			return true, nil
		})
		if err != nil {
			t.Fatalf("source-only retry failed: %v", err)
		}
		if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || !found {
			t.Fatalf("source lost: %v %v", found, err)
		}
		if !eligible && s.state.chronicleOriginCache.Load() != prior {
			t.Fatal("rolled-back warmup published cache")
		}
		if !eligible {
			if _, found, err := s.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
				t.Fatalf("rolled-back warmup retained provenance: %v %v", found, err)
			}
		}
		return eligible, wrapped != nil && wrapped.warmBudget
	}
	low, high := 0, bolt.MaxTransactionOps
	for low+1 < high {
		mid := (low + high) / 2
		if eligible, _ := probe(mid); eligible {
			low = mid
		} else {
			high = mid
		}
	}
	eligible, warmBudget := probe(low + 2)
	if eligible || !warmBudget {
		t.Fatalf("did not exhaust budget during warmup: success boundary=%d eligible=%v warmBudget=%v", low, eligible, warmBudget)
	}
}

func TestChronicleOriginNowKeepsPreparedReceiptAcrossConcurrentRolloverRefresh(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	boundary := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	at, receipt, ok := s.tryChronicleAcquisitionNow(func() time.Time {
		// Model a maintenance refresh after the caller samples the boundary.
		if !s.warmChronicleAcquisitionAt(ctx, boundary.Add(time.Second)) {
			t.Fatal("rollover maintenance failed")
		}
		return boundary
	})
	if !ok || !at.Equal(boundary) || !receipt.NotBefore.Equal(boundary) {
		t.Fatalf("prepared boundary receipt lost to refresh: %v %+v %v", at, receipt, ok)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "A first visit racing the hour refresh", 512)
	if eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err != nil || !eligible {
		t.Fatalf("first visit was not eligible: %v %v", eligible, err)
	}
}

func TestChronicleOriginNowRevalidatesDeletionAfterSnapshot(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at, receipt, ok := s.tryChronicleAcquisitionNow(func() time.Time {
		now := time.Now().UTC()
		if err := s.DeleteChronicle(ctx, observationTimelineHourID(now)); err != nil {
			t.Fatal(err)
		}
		return now
	})
	if !ok {
		t.Fatal("expected the retained snapshot to be selected")
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "A synthetic visit with a stale snapshot", 512)
	if eligible, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err != nil || eligible {
		t.Fatalf("intervening deletion authorized stale snapshot: %v %v", eligible, err)
	}
}
func TestChronicleOriginNowRejectsConcurrentClose(t *testing.T) {
	s := openReplicaTestStore(t)
	_, _, ok := s.tryChronicleAcquisitionNow(func() time.Time {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return time.Now().UTC()
	})
	if ok {
		t.Fatal("closed store returned a snapshot receipt")
	}
}

func TestChronicleOriginSnapshotRetainsRolloverReceiptBetweenSlotLoads(t *testing.T) {
	s := openReplicaTestStore(t)
	boundary := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	next := s.state.chronicleOriginNext.Load()
	if !s.warmChronicleAcquisitionAt(context.Background(), boundary.Add(time.Second)) {
		t.Fatal("rollover refresh failed")
	}
	current := s.state.chronicleOriginCache.Load()
	receipt, ok := s.selectChronicleAcquisition(boundary, boundary, current, next)
	if !ok || !receipt.NotBefore.Equal(boundary) {
		t.Fatalf("interleaved slot loads lost prepared receipt: %+v %v", receipt, ok)
	}
}
