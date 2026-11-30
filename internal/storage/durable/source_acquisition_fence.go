package durable

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage"
)

// TrySourceAcquisitionFence must be called before reading any native content.
// It never waits for storage. An unavailable fence prevents that acquisition.
func (s *Store) TrySourceAcquisitionFence() (capture.SourceAcquisitionFence, bool) {
	if s == nil || s.state == nil {
		return capture.SourceAcquisitionFence{}, false
	}
	state := s.state
	if state.sourceAcquisitionDomain == nil || state.chronicleOriginClosed.Load() || state.deletionPending.Load() || state.sourceAcquisitionExhausted.Load() || state.sourceAcquisitionBulk.Load() != 0 || state.sourceAcquisitionBulkIntent.Load() != 0 {
		return capture.SourceAcquisitionFence{}, false
	}
	epoch := state.sourceAcquisitionEpoch.Load()
	if state.chronicleOriginClosed.Load() || state.deletionPending.Load() || state.sourceAcquisitionExhausted.Load() || state.sourceAcquisitionBulk.Load() != 0 || state.sourceAcquisitionBulkIntent.Load() != 0 {
		return capture.SourceAcquisitionFence{}, false
	}
	return state.sourceAcquisitionDomain.Fence(epoch), true
}

// TryApplyAcquiredActivity orders a capture's in-memory effect with source
// erasure. It only calls the bounded activity engine, never caller callbacks or
// storage, while holding the publication fence.
func (s *Store) TryApplyAcquiredActivity(ctx context.Context, engine *activity.Engine, event activity.Event) ([]activity.Segment, error) {
	fence, ok := capture.SourceAcquisitionFenceFrom(ctx)
	if !ok || s == nil || s.state == nil || engine == nil {
		return nil, capture.ErrSourceAcquisitionSuperseded
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := s.state
	delay := time.Millisecond
	timer := time.NewTimer(delay)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if state.chronicleOriginClosed.Load() || state.deletionPending.Load() || state.sourceAcquisitionExhausted.Load() || state.sourceAcquisitionBulk.Load() != 0 || state.sourceAcquisitionBulkIntent.Load() != 0 || !fence.Matches(state.sourceAcquisitionDomain, state.sourceAcquisitionEpoch.Load()) {
			return nil, capture.ErrSourceAcquisitionSuperseded
		}
		if state.mu.TryRLock() {
			if state.closed || state.db == nil {
				state.mu.RUnlock()
				return nil, capture.ErrSourceAcquisitionSuperseded
			}
			if state.publicationMu.TryRLock() {
				if state.deletionPending.Load() || state.sourceAcquisitionExhausted.Load() || state.sourceAcquisitionBulk.Load() != 0 || state.sourceAcquisitionBulkIntent.Load() != 0 || !fence.Matches(state.sourceAcquisitionDomain, state.sourceAcquisitionEpoch.Load()) {
					state.publicationMu.RUnlock()
					state.mu.RUnlock()
					return nil, capture.ErrSourceAcquisitionSuperseded
				}
				if err := ctx.Err(); err != nil {
					state.publicationMu.RUnlock()
					state.mu.RUnlock()
					return nil, err
				}
				segments, err := engine.Apply(event)
				state.publicationMu.RUnlock()
				state.mu.RUnlock()
				return segments, err
			}
			state.mu.RUnlock()
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
		if delay < 16*time.Millisecond {
			delay *= 2
		}
	}
}

func (tx *Tx) markSourceErasure() {
	tx.mu.Lock()
	tx.sourceErasure = true
	tx.mu.Unlock()
}

// BeginSourceAcquisitionErasure blocks new fenced acquisitions for the whole
// multi-page erasure. The returned release is idempotent and must be deferred.
// No store locks remain held while the caller enumerates and deletes records.
func (s *Store) BeginSourceAcquisitionErasure(ctx context.Context) (func(), error) {
	if ctx == nil {
		return nil, &storage.StoreError{Code: storage.Invalid}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || s.state == nil {
		return nil, &storage.StoreError{Code: storage.Closed}
	}
	state := s.state
	// Announce writer intent before trying locks: new capture writes cannot
	// continually overtake a waiting erasure. A cancelled attempt removes only
	// its own intent and never leaves the gate closed.
	if !incrementSourceAcquisitionCounter(&state.sourceAcquisitionBulkIntent) {
		return nil, &storage.StoreError{Code: storage.Incomplete}
	}
	defer state.sourceAcquisitionBulkIntent.Add(^uint64(0))
	delay := time.Millisecond
	timer := time.NewTimer(delay)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if state.mu.TryRLock() {
			if state.closed || state.db == nil {
				state.mu.RUnlock()
				return nil, &storage.StoreError{Code: storage.Closed}
			}
			if state.publicationMu.TryLock() {
				if err := ctx.Err(); err != nil {
					state.publicationMu.Unlock()
					state.mu.RUnlock()
					return nil, err
				}
				if !incrementSourceAcquisitionCounter(&state.sourceAcquisitionBulk) {
					state.publicationMu.Unlock()
					state.mu.RUnlock()
					return nil, &storage.StoreError{Code: storage.Incomplete}
				}
				state.advanceSourceAcquisitionEpoch()
				state.publicationMu.Unlock()
				state.mu.RUnlock()
				var once sync.Once
				return func() { once.Do(func() { state.sourceAcquisitionBulk.Add(^uint64(0)) }) }, nil
			}
			state.mu.RUnlock()
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
		if delay < 16*time.Millisecond {
			delay *= 2
		}
	}
}

func incrementSourceAcquisitionCounter(counter *atomic.Uint64) bool {
	for {
		value := counter.Load()
		if value == ^uint64(0) {
			return false
		}
		if counter.CompareAndSwap(value, value+1) {
			return true
		}
	}
}

// The caller holds publicationMu. Exhaustion permanently rejects native
// acquisitions for this store instance rather than wrapping its generation.
func (s *storeState) advanceSourceAcquisitionEpoch() {
	defer s.notifySourceErasureSubscribers()
	if s.sourceAcquisitionEpoch.Load() == ^uint64(0) {
		s.sourceAcquisitionExhausted.Store(true)
	} else {
		s.sourceAcquisitionEpoch.Add(1)
	}
}

// PublishAcquiredNotification orders a bounded, in-memory publication with
// source erasure. publish must never access storage, block on external work, or
// invoke arbitrary callbacks: it runs while both store read locks are held.
// Refusal is conservative; callers may rely on persisted-history repair.
func (s *Store) PublishAcquiredNotification(ctx context.Context, publish func()) bool {
	if ctx == nil {
		return false
	}
	fence, ok := capture.SourceAcquisitionFenceFrom(ctx)
	if !ok || ctx.Err() != nil || publish == nil || s == nil || s.state == nil {
		return false
	}
	state := s.state
	if !state.mu.TryRLock() {
		return false
	}
	defer state.mu.RUnlock()
	if state.closed || state.db == nil || !state.publicationMu.TryRLock() {
		return false
	}
	defer state.publicationMu.RUnlock()
	if ctx.Err() != nil || state.chronicleOriginClosed.Load() || state.deletionPending.Load() || state.sourceAcquisitionExhausted.Load() || state.sourceAcquisitionBulk.Load() != 0 || state.sourceAcquisitionBulkIntent.Load() != 0 || !fence.Matches(state.sourceAcquisitionDomain, state.sourceAcquisitionEpoch.Load()) {
		return false
	}
	publish()
	return true
}
