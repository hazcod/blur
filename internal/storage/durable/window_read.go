package durable

import (
	"context"
	"time"

	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// windowRead owns an optional lifetime lease for an ordinary consistent
// multi-transaction scan. Recovery scans use unpinned reads and their own
// optimistic publication fence.
type windowRead struct {
	store  *Store
	pinned bool
}

func (s *Store) beginWindowRead(ctx context.Context) (windowRead, error) {
	if ctx == nil {
		return windowRead{}, &storage.StoreError{Code: storage.Invalid}
	}
	if s == nil || s.state == nil {
		return windowRead{}, &storage.StoreError{Code: storage.Closed}
	}
	state := s.state
	var timer *time.Timer
	delay := time.Millisecond
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return windowRead{}, ctx.Err()
		default:
		}
		if state.deletionPending.Load() {
			return windowRead{}, ErrDeletionPending
		}
		if state.mu.TryRLock() {
			if state.closed || state.db == nil {
				state.mu.RUnlock()
				return windowRead{}, &storage.StoreError{Code: storage.Closed}
			}
			if state.deletionPending.Load() {
				state.mu.RUnlock()
				return windowRead{}, ErrDeletionPending
			}
			// Match writers: lifetime precedes publication. Never wait for
			// publication while holding lifetime, so cancellation and Close
			// can proceed even if another writer is stalled.
			if state.publicationMu.TryRLock() {
				select {
				case <-ctx.Done():
					state.publicationMu.RUnlock()
					state.mu.RUnlock()
					return windowRead{}, ctx.Err()
				default:
					return windowRead{store: s, pinned: true}, nil
				}
			}
			state.mu.RUnlock()
		}
		if timer == nil {
			timer = time.NewTimer(delay)
		} else {
			timer.Reset(delay)
		}
		select {
		case <-ctx.Done():
			return windowRead{}, ctx.Err()
		case <-timer.C:
		}
		if delay < 16*time.Millisecond {
			delay *= 2
		}
	}
}

func (r windowRead) close() {
	if r.pinned {
		r.store.state.publicationMu.RUnlock()
		r.store.state.mu.RUnlock()
	}
}

func (r windowRead) view(ctx context.Context, limit int, callback func(bolt.Reader) error) error {
	if r.pinned {
		return r.store.viewLockedWithReadLimit(ctx, limit, callback)
	}
	return r.store.viewWithReadLimit(ctx, limit, callback)
}
