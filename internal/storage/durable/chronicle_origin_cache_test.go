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
	if _, ok := reader.TryChronicleAcquisition(at.Add(time.Hour)); ok {
		t.Fatal("cache accepted different hour")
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
		}()
	}
	close(start)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if s.state.chronicleOriginCache.Load() != nil {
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
		return tx.PutIndexRecord(chronicleExplicitErasureNS, observationTimelineHourID(now), []byte("invalid"))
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
