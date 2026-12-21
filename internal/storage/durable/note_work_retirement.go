package durable

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const noteWorkRetiredGroup byte = 0x44
const noteWorkRetiredKind byte = 0x01
const noteWorkRetiredNamespace = "note-work-retired-v1"

func (s *Store) noteWorkRetiredKey(source string) []byte {
	return s.logicalKey(noteWorkRetiredGroup, noteWorkRetiredKind, noteWorkRetiredNamespace, source)
}
func (s *Store) noteWorkRetiredReader(r bolt.Reader, source string) (bool, error) {
	key := s.noteWorkRetiredKey(source)
	defer clear(key)
	b, found, err := r.Get(key)
	if err != nil {
		return false, mapStorePhysicalError(err)
	}
	if !found {
		return false, nil
	}
	defer clear(b)
	plain, err := s.open(key, noteWorkRetiredNamespace, b)
	if err != nil {
		return false, ErrCorrupt
	}
	defer clear(plain)
	if !bytes.Equal(plain, []byte(source)) {
		return false, ErrCorrupt
	}
	return true, nil
}

// Caller holds tx.mu. This one write retires arbitrarily many old receipts in
// the same transaction that publishes the new note revision.
func (tx *Tx) retireNoteWorkLocked(source string) error {
	// Retire the common one-bucket case in the revision transaction. For
	// larger histories, this same transaction deletes at most one bucket and
	// marks every remaining bucket retired before the new head is visible.
	done, err := tx.removeNoteWorkBatchLocked(source, 1)
	if err != nil || done {
		return err
	}
	key := tx.store.noteWorkRetiredKey(source)
	defer clear(key)
	b, err := tx.store.seal(key, noteWorkRetiredNamespace, []byte(source))
	if err != nil {
		return err
	}
	defer clear(b)
	return tx.writeEntryLocked(key, b, true)
}

func (s *Store) wakeNoteWorkRetirement() {
	if s == nil || s.state == nil {
		return
	}
	select {
	case s.state.noteRetirementWake <- struct{}{}:
	default:
	}
}

// drainNoteWorkRetirement performs one bounded, resumable transaction. A
// source's marker is removed only after every old receipt is gone.
func (s *Store) drainNoteWorkRetirement(ctx context.Context) (bool, error) {
	// An idle queue is the common case at every open and after every note
	// save. Establish it with a read: a write transaction holds the
	// publication lock, and an Ask or Search that begins while it is held is
	// rejected as changing memory. A marker committed after this read wakes
	// the worker again once its transaction returns.
	pending := false
	if err := s.view(ctx, func(reader bolt.Reader) error {
		entries, more, err := reader.Scan([]byte{noteWorkRetiredGroup, noteWorkRetiredKind}, nil, 1, 1024)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		if len(entries) == 0 && more {
			return ErrCorrupt
		}
		pending = len(entries) > 0
		return nil
	}); err != nil || !pending {
		return false, err
	}
	found := false
	err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		entries, more, err := tx.writer.Scan([]byte{noteWorkRetiredGroup, noteWorkRetiredKind}, nil, 1, 1024)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		if len(entries) == 0 {
			if more {
				return ErrCorrupt
			}
			return nil
		}
		found = true
		e := entries[0]
		plain, err := s.open(e.Key, noteWorkRetiredNamespace, e.Value)
		if err != nil {
			return ErrCorrupt
		}
		defer clear(plain)
		source := string(plain)
		if !validHash(source) {
			return ErrCorrupt
		}
		expected := s.noteWorkRetiredKey(source)
		defer clear(expected)
		if !bytes.Equal(expected, e.Key) {
			return ErrCorrupt
		}
		complete, err := tx.removeNoteWorkBatchLocked(source, 1)
		if err != nil {
			return err
		}
		if complete {
			return tx.deleteKnownEntryLocked(e.Key, e.Value)
		}
		return nil
	})
	return found, err
}

func (s *Store) startNoteWorkRetirement() {
	state := s.state
	go func() {
		defer close(state.noteRetirementStopped)
		for {
			select {
			case <-state.noteRetirementDone:
				return
			case <-state.noteRetirementWake:
			}
			for {
				select {
				case <-state.noteRetirementDone:
					return
				default:
				}
				more, err := s.drainNoteWorkRetirement(context.Background())
				if err != nil {
					if !errors.Is(err, ErrDeletionPending) {
						break
					}
					timer := time.NewTimer(100 * time.Millisecond)
					select {
					case <-state.noteRetirementDone:
						if !timer.Stop() {
							<-timer.C
						}
						return
					case <-timer.C:
					}
					continue
				}
				if !more {
					break
				}
			}
		}
	}()
	s.wakeNoteWorkRetirement()
}
