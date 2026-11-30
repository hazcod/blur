package durable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func chronicleErasureSourceID(hour string) string {
	sum := sha256.Sum256([]byte("chronicle-erasure-v1\x00" + hour))
	return hex.EncodeToString(sum[:])
}

// The shared erasure gate prevents both stale reads and writes while question
// copies and reverse links are removed in individually bounded transactions.
func (s *Store) deleteChronicleStaged(ctx context.Context, hour string, afterStep func() error) error {
	return s.runChronicleStagedErasure(ctx, hour, afterStep, false, nil, nil)
}

func (s *Store) runChronicleStagedErasure(ctx context.Context, hour string, afterStep func() error, resumeOnly bool, admit func(bolt.Reader) (bool, error), worked *bool) error {
	if ctx == nil || !validChronicleHourID(hour) {
		return &storage.StoreError{Code: storage.Invalid}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.state == nil {
		return &storage.StoreError{Code: storage.Closed}
	}
	state := s.state
	state.deletionPending.Store(true)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.deletionPending.Store(true)
	if state.closed || state.db == nil {
		return &storage.StoreError{Code: storage.Closed}
	}
	j, found, err := s.readSourceErasureLocked(ctx)
	if err != nil {
		return err
	}
	durable := found
	defer func() {
		if !durable {
			state.deletionPending.Store(false)
		}
	}()
	// Admission authorizes a new intent. Once a matching journal is durable,
	// resume it even if the original selection predicate no longer holds.
	if admit != nil && !found {
		var allowed bool
		var checkErr error
		err := state.db.View(ctx, func(r bolt.Reader) error {
			allowed, checkErr = admit(r)
			return checkErr
		})
		if checkErr != nil {
			return checkErr
		}
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if !allowed {
			return nil
		}
	}
	if found {
		if j.Phase != 17 || j.RecapHour != hour {
			return ErrDeletionPending
		}
		if !resumeOnly && admit == nil {
			if err := s.updateLocked(ctx, func(tx *Tx) error { return tx.advanceChronicleExplicitErasure(hour) }); err != nil {
				return err
			}
		}
	} else {
		if resumeOnly {
			return nil
		}
		var exists bool
		var readErr error
		err = state.db.View(ctx, func(r bolt.Reader) error {
			var raw []byte
			raw, exists, readErr = s.readIndexValueReader(r, chronicleNS, hour, chronicle.MaxSummaryBytes+(16<<10))
			clear(raw)
			return readErr
		})
		if readErr != nil {
			return readErr
		}
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if !exists {
			// A direct deletion still fences an already-submitted job even if
			// another operation removed the row before this lock was acquired.
			// A stale bulk handoff, however, must remain a genuine no-op.
			if admit == nil {
				return s.updateLocked(ctx, func(tx *Tx) error {
					if err := tx.advanceChronicleGenerationEpoch(hour); err != nil {
						return err
					}
					return tx.advanceChronicleExplicitErasure(hour)
				})
			}
			return nil
		}
		loc, zone := s.rollupLocation()
		j = sourceErasure{SourceID: chronicleErasureSourceID(hour), Phase: 17, RecapHour: hour, RecapZone: zone}
		// Prove the final catalog and rollup transaction fits before committing
		// an intent. Simulate journal creation and removal as well, so the
		// preflight has a stricter budget than the eventual final transaction.
		preflightComplete := false
		preflightErr := s.updateLocked(ctx, func(tx *Tx) error {
			summary, found, err := tx.readChronicleForErasure(hour)
			if err != nil || !found {
				if err != nil {
					return err
				}
				return ErrCorrupt
			}
			finalJournal := j
			finalJournal.RecapLinks = true
			finalJournal.RecapIndex = len(summary.DependencyIDs())
			if err := tx.putIndexRecord(erasureNamespace, erasureJournalID, mustJSON(finalJournal)); err != nil {
				return err
			}
			if err := tx.finishChronicleErasureAt(summary, loc, zone); err != nil {
				return err
			}
			if err := tx.deleteKnowledgeRecord(erasureNamespace, erasureJournalID); err != nil {
				return err
			}
			tx.mu.Lock()
			err = tx.flushManifestLocked()
			tx.mu.Unlock()
			if err != nil {
				return err
			}
			preflightComplete = true
			return context.Canceled // roll back every preflight write
		})
		if !preflightComplete {
			return preflightErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.updateLocked(ctx, func(tx *Tx) error {
			if err := tx.advanceChronicleGenerationEpoch(hour); err != nil {
				return err
			}
			if admit == nil {
				if err := tx.advanceChronicleExplicitErasure(hour); err != nil {
					return err
				}
			}
			return tx.putIndexRecord(erasureNamespace, erasureJournalID, mustJSON(j))
		}); err != nil {
			return err
		}
		durable = true
	}
	if worked != nil {
		*worked = true
	}
	_, err = s.runSourceErasureLocked(ctx, &j, afterStep)
	return err
}

// eraseChronicleProjectionStep removes at most one question copy or reverse
// link. It never deletes the forward row, so callers can choose their own
// bounded finalization while the relevant publication gate remains closed.
func (tx *Tx) eraseChronicleProjectionStep(j *sourceErasure) (chronicle.Summary, bool, error) {
	summary, found, err := tx.readChronicleForErasure(j.RecapHour)
	if err != nil {
		return chronicle.Summary{}, false, err
	}
	if !found {
		return chronicle.Summary{}, false, ErrCorrupt
	}
	if !j.RecapLinks {
		date, next, found, err := tx.chronicleFollowUpNextDate(summary, j.RecapAfter)
		if err != nil {
			return chronicle.Summary{}, false, err
		}
		if found {
			if err := tx.removeChronicleFollowUpDate(summary, date); err != nil {
				return chronicle.Summary{}, false, err
			}
			j.RecapAfter = next
			return summary, false, nil
		}
		j.RecapAfter = ""
		j.RecapLinks = true
		return summary, false, nil
	}
	dependencies := summary.DependencyIDs()
	if j.RecapIndex > len(dependencies) {
		return chronicle.Summary{}, false, ErrCorrupt
	}
	if j.RecapIndex < len(dependencies) {
		if err := tx.removeChronicleSource(dependencies[j.RecapIndex], summary.HourID); err != nil {
			return chronicle.Summary{}, false, err
		}
		j.RecapIndex++
		return summary, false, nil
	}
	return summary, true, nil
}

func (tx *Tx) eraseChronicleStep(j *sourceErasure) (bool, error) {
	summary, ready, err := tx.eraseChronicleProjectionStep(j)
	if err != nil || !ready {
		return false, err
	}
	loc, err := time.LoadLocation(j.RecapZone)
	if err != nil {
		return false, ErrCorrupt
	}
	if err := tx.finishChronicleErasureAt(summary, loc, j.RecapZone); err != nil {
		return false, err
	}
	return true, nil
}
