package durable

import (
	"context"
	"sync/atomic"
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
	return s.tryChronicleAcquisitionAt(at, time.Now().UTC())
}

// TryChronicleAcquisitionNow snapshots available receipts before sampling the
// acquisition time. The caller must invoke it before reading content.
func (s *Store) TryChronicleAcquisitionNow() (time.Time, chronicle.AcquisitionReceipt, bool) {
	return s.tryChronicleAcquisitionNow(func() time.Time { return time.Now().UTC() })
}

func (s *Store) tryChronicleAcquisitionNow(clock func() time.Time) (time.Time, chronicle.AcquisitionReceipt, bool) {
	if s == nil || s.state == nil || s.state.chronicleOriginClosed.Load() {
		return clock().UTC(), chronicle.AcquisitionReceipt{}, false
	}
	// Maintenance publishes current before next. Loading in reverse order
	// retains the boundary receipt when those publications straddle this read.
	next := s.state.chronicleOriginNext.Load()
	current := s.state.chronicleOriginCache.Load()
	at := clock().UTC().Round(0)
	receipt, ok := s.selectChronicleAcquisition(at, at, current, next)
	return at, receipt, ok
}

func (s *Store) tryChronicleAcquisitionAt(at, now time.Time) (chronicle.AcquisitionReceipt, bool) {
	if s == nil || s.state == nil {
		return chronicle.AcquisitionReceipt{}, false
	}
	return s.selectChronicleAcquisition(at, now, s.state.chronicleOriginCache.Load(), s.state.chronicleOriginNext.Load())
}

func (s *Store) selectChronicleAcquisition(at, now time.Time, current, next *chronicleAcquisitionCacheEntry) (chronicle.AcquisitionReceipt, bool) {
	if s.state.chronicleOriginClosed.Load() || !validCaptureTime(at) || at.After(now) || observationTimelineHourID(at) != observationTimelineHourID(now) {
		return chronicle.AcquisitionReceipt{}, false
	}
	var selected *chronicleAcquisitionCacheEntry
	for _, value := range []*chronicleAcquisitionCacheEntry{current, next} {
		if value == nil || at.Before(value.receipt.NotBefore) || observationTimelineHourID(at) != value.receipt.Generation.HourID {
			continue
		}
		if selected == nil || value.sequence > selected.sequence {
			selected = value
		}
	}
	if selected == nil || s.state.chronicleOriginClosed.Load() {
		return chronicle.AcquisitionReceipt{}, false
	}
	return selected.receipt, true
}

// WarmChronicleAcquisition refreshes the current and next hour without waiting
// for store locks. It is optional background work; false requests a later retry.
// Reads and sequence allocation are serialized with writers so delayed
// publication cannot replace a newer receipt. Old receipts remain subject to
// transactional validation when their associated content is saved.
func (s *Store) WarmChronicleAcquisition(ctx context.Context) bool {
	return s.warmChronicleAcquisition(ctx)
}

func (s *Store) warmChronicleAcquisition(ctx context.Context) bool {
	return s.warmChronicleAcquisitionAt(ctx, time.Now().UTC().Round(0))
}

func (s *Store) warmChronicleAcquisitionAt(ctx context.Context, at time.Time) bool {
	if ctx == nil || ctx.Err() != nil || s == nil || s.state == nil || s.state.deletionPending.Load() || !validCaptureTime(at) {
		return false
	}
	state := s.state
	if !state.mu.TryRLock() {
		return false
	}
	defer state.mu.RUnlock()
	if state.closed || state.db == nil || state.deletionPending.Load() || !state.publicationMu.TryLock() {
		return false
	}
	defer state.publicationMu.Unlock()
	var current, next chronicle.AcquisitionReceipt
	var sequence uint64
	var nextReady bool
	err := state.db.View(ctx, func(reader bolt.Reader) error {
		at = at.UTC().Round(0)
		var err error
		current, err = s.chronicleAcquisitionReceiptReader(reader, at)
		if err != nil {
			return err
		}
		next, err = s.chronicleAcquisitionReceiptReader(reader, at.Truncate(time.Hour).Add(time.Hour))
		nextReady = err == nil
		sequence = state.chronicleOriginSequence.Add(1)
		return nil
	})
	if err != nil || sequence == 0 {
		return false
	}
	s.publishChronicleAcquisition(current, sequence)
	if nextReady {
		s.publishChronicleAcquisitionNext(next, sequence)
	}
	return nextReady
}

func (s *Store) publishChronicleAcquisition(receipt chronicle.AcquisitionReceipt, sequence uint64) {
	if s != nil && s.state != nil {
		s.publishChronicleCache(&s.state.chronicleOriginCache, receipt, sequence)
	}
}

func (s *Store) publishChronicleAcquisitionNext(receipt chronicle.AcquisitionReceipt, sequence uint64) {
	if s != nil && s.state != nil {
		s.publishChronicleCache(&s.state.chronicleOriginNext, receipt, sequence)
	}
}

func (s *Store) publishChronicleCache(slot *atomic.Pointer[chronicleAcquisitionCacheEntry], receipt chronicle.AcquisitionReceipt, sequence uint64) {
	if s == nil || s.state == nil || s.state.chronicleOriginClosed.Load() || sequence == 0 {
		return
	}
	value := &chronicleAcquisitionCacheEntry{receipt: receipt, sequence: sequence}
	for {
		if s.state.chronicleOriginClosed.Load() {
			return
		}
		previous := slot.Load()
		if previous != nil && previous.sequence >= sequence {
			return
		}
		if slot.CompareAndSwap(previous, value) {
			if s.state.chronicleOriginClosed.Load() {
				slot.CompareAndSwap(value, nil)
			}
			return
		}
	}
}
