package durable

import (
	"context"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// BeginChronicleAcquisition takes a single consistent snapshot before a
// trusted caller starts capturing. Callers must retain this exact receipt
// across retries rather than claim another after acquiring the content.
// It must not be issued on behalf of already acquired or external input.
func (s *Store) BeginChronicleAcquisition(ctx context.Context, notBefore time.Time) (chronicle.AcquisitionReceipt, error) {
	if ctx == nil || !validCaptureTime(notBefore) {
		return chronicle.AcquisitionReceipt{}, &storage.StoreError{Code: storage.Invalid}
	}
	notBefore = notBefore.UTC().Round(0)
	var receipt chronicle.AcquisitionReceipt
	err := s.view(ctx, func(r bolt.Reader) error {
		var err error
		receipt, err = s.chronicleAcquisitionReceiptReader(r, notBefore)
		return err
	})
	if err != nil {
		return chronicle.AcquisitionReceipt{}, err
	}
	return receipt, nil
}

func (s *Store) chronicleAcquisitionReceiptReader(r bolt.Reader, notBefore time.Time) (chronicle.AcquisitionReceipt, error) {
	hour := observationTimelineHourID(notBefore)
	journal, pending, err := s.chronicleErasureReader(r)
	if err != nil {
		return chronicle.AcquisitionReceipt{}, err
	}
	if pending && journal.Hours {
		return chronicle.AcquisitionReceipt{}, chronicle.ErrGenerationSuperseded
	}
	generation, err := s.chronicleGenerationReceiptReader(r, hour)
	if err != nil {
		return chronicle.AcquisitionReceipt{}, err
	}
	global, err := s.chronicleExplicitErasureEpochReader(r, "all")
	if err != nil {
		return chronicle.AcquisitionReceipt{}, err
	}
	local, err := s.chronicleExplicitErasureEpochReader(r, hour)
	if err != nil {
		return chronicle.AcquisitionReceipt{}, err
	}
	return chronicle.AcquisitionReceipt{Generation: generation, ExplicitGlobal: global, ExplicitHour: local, NotBefore: notBefore}, nil
}

// BeginUnverifiedChronicleGeneration checks known deletion intent without
// claiming that previously read content has an acquisition receipt.
func (s *Store) BeginUnverifiedChronicleGeneration(ctx context.Context, start time.Time) (chronicle.GenerationReceipt, error) {
	if ctx == nil || start.IsZero() || start.Location() != time.UTC || !start.Equal(start.Truncate(time.Hour)) {
		return chronicle.GenerationReceipt{}, &storage.StoreError{Code: storage.Invalid}
	}
	var generation chronicle.GenerationReceipt
	err := s.view(ctx, func(r bolt.Reader) error {
		snapshot, err := s.chronicleAcquisitionReceiptReader(r, start)
		if err != nil {
			return err
		}
		if snapshot.ExplicitGlobal != 0 || snapshot.ExplicitHour != 0 {
			return chronicle.ErrGenerationSuperseded
		}
		generation = snapshot.Generation
		return nil
	})
	return generation, err
}

// TryChronicleAcquisition never touches storage or waits for store locks. A
// stale cached receipt is safe only because every provenance write rechecks it
// against current epochs in its own transaction.
type chronicleAcquisitionCacheEntry struct {
	receipt  chronicle.AcquisitionReceipt
	sequence uint64
}

func (s *Store) TryChronicleAcquisition(at time.Time) (chronicle.AcquisitionReceipt, bool) {
	if s == nil || s.state == nil || s.state.chronicleOriginClosed.Load() || !validCaptureTime(at) {
		return chronicle.AcquisitionReceipt{}, false
	}
	value := s.state.chronicleOriginCache.Load()
	if value == nil || at.Before(value.receipt.NotBefore) || observationTimelineHourID(at) != value.receipt.Generation.HourID {
		return chronicle.AcquisitionReceipt{}, false
	}
	if s.state.chronicleOriginClosed.Load() {
		return chronicle.AcquisitionReceipt{}, false
	}
	return value.receipt, true
}

// Refresh after an erasure has completed, outside the capture event loop.
// Try the store locks without waiting; deletion must not wait for unrelated
// work after it has committed. Serialize the read and sequence allocation
// with writers so delayed publication cannot replace a newer receipt. Failure
// leaves the old receipt in place, where publication validation rejects it.
func (s *Store) warmChronicleAcquisition(ctx context.Context) {
	if ctx == nil || ctx.Err() != nil || s == nil || s.state == nil || s.state.deletionPending.Load() {
		return
	}
	state := s.state
	if !state.mu.TryRLock() {
		return
	}
	defer state.mu.RUnlock()
	if state.closed || state.db == nil || state.deletionPending.Load() || !state.publicationMu.TryLock() {
		return
	}
	defer state.publicationMu.Unlock()
	var receipt chronicle.AcquisitionReceipt
	var sequence uint64
	err := state.db.View(ctx, func(reader bolt.Reader) error {
		var err error
		receipt, err = s.chronicleAcquisitionReceiptReader(reader, time.Now().UTC())
		if err == nil {
			sequence = state.chronicleOriginSequence.Add(1)
		}
		return err
	})
	if err == nil {
		s.publishChronicleAcquisition(receipt, sequence)
	}
}

func (s *Store) publishChronicleAcquisition(receipt chronicle.AcquisitionReceipt, sequence uint64) {
	if s == nil || s.state == nil || s.state.chronicleOriginClosed.Load() || sequence == 0 {
		return
	}
	value := &chronicleAcquisitionCacheEntry{receipt: receipt, sequence: sequence}
	for {
		if s.state.chronicleOriginClosed.Load() {
			return
		}
		previous := s.state.chronicleOriginCache.Load()
		if previous != nil && previous.sequence >= sequence {
			return
		}
		if s.state.chronicleOriginCache.CompareAndSwap(previous, value) {
			if s.state.chronicleOriginClosed.Load() {
				s.state.chronicleOriginCache.CompareAndSwap(value, nil)
			}
			return
		}
	}
}
