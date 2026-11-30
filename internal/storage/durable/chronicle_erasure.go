package durable

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

var errChronicleErasurePending = errors.New("chronicle erasure in progress")

// Recap erasure is independent of the original-source deletion coordinator.
// Its journal gates publication/reads across restart without taking ownership
// of state.deletionPending, whose exclusive source-erasure protocol is separate.
type chronicleErasure struct {
	Version int
	Hours   bool
	Phase   string
}

func (s *Store) chronicleErasureReader(reader bolt.Reader) (chronicleErasure, bool, error) {
	var j chronicleErasure
	raw, found, err := s.readIndexValueReader(reader, "chronicle-rollup-meta", "erasing", 128)
	if err != nil || !found {
		return j, found, err
	}
	defer clear(raw)
	if json.Unmarshal(raw, &j) != nil || j.Version != 1 || j.Phase != "hours" && j.Phase != "rollups" || j.Phase == "hours" && !j.Hours {
		return j, false, ErrCorrupt
	}
	return j, true, nil
}

func (s *Store) beginChronicleErasure(ctx context.Context, hours bool) error {
	return s.Update(ctx, func(tx *Tx) error {
		j, found, err := s.chronicleErasureReader(tx.writer)
		if err != nil {
			return err
		}
		if found && (!hours || j.Hours) {
			if hours {
				// This is a new explicit request even when it resumes an older
				// journal, including one created before intent tracking existed.
				return tx.advanceChronicleExplicitErasure("all")
			}
			return nil
		}
		if err := tx.advanceRollupEpoch(); err != nil {
			return err
		}
		if hours {
			if err := tx.advanceChronicleGenerationEpoch("all"); err != nil {
				return err
			}
			if err := tx.advanceChronicleExplicitErasure("all"); err != nil {
				return err
			}
		}
		j = chronicleErasure{Version: 1, Hours: hours, Phase: "rollups"}
		if hours {
			j.Phase = "hours"
		}
		return tx.putIndexRecord("chronicle-rollup-meta", "erasing", mustJSON(j))
	})
}

// StartChronicleErasure durably starts erasure of recaps and rollups. The
// caller must run ResumeChronicleErasure until no work remains; the operation
// can also be resumed after reopening the store. It returns ErrDeletionPending
// if a source erasure must be completed before this intent can be recorded.
func (s *Store) StartChronicleErasure(ctx context.Context) error {
	return s.beginChronicleErasure(ctx, true)
}

// One transaction deletes one hour OR one bounded rollup-cleanup quantum.
// Checking the empty catalog and lifting the gate happen in the same writer
// transaction; the ending epoch also fences any work claimed during erasure.
type denseChronicleTarget struct {
	hour  string
	epoch uint64
}

func (tx *Tx) resumeChronicleErasure() (bool, error) {
	return tx.resumeChronicleErasureTarget(nil)
}

func (tx *Tx) resumeChronicleErasureTarget(target *denseChronicleTarget) (bool, error) {
	j, found, err := tx.store.chronicleErasureReader(tx.writer)
	if err != nil || !found {
		return !found, err
	}
	if j.Phase == "hours" {
		dates, _, err := tx.readChronicleDays()
		if err != nil {
			return false, err
		}
		if len(dates) != 0 {
			ids, found, err := tx.readChronicleDay(dates[0])
			if err != nil {
				return false, err
			}
			if !found || len(ids) == 0 {
				return false, ErrCorrupt
			}
			if target != nil {
				epoch, err := tx.store.rollupEpochReader(tx.writer)
				if err != nil {
					return false, err
				}
				*target = denseChronicleTarget{hour: ids[0], epoch: epoch}
			}
			return false, tx.deleteChronicle(ids[0])
		}
		j.Phase = "rollups"
		return false, tx.putIndexRecord("chronicle-rollup-meta", "erasing", mustJSON(j))
	}
	shards, err := tx.readRollupShards()
	if err != nil {
		return false, err
	}
	if len(shards) != 0 {
		ids, found, err := tx.readRollupShard(shards[0])
		if err != nil {
			return false, err
		}
		if !found || len(ids) == 0 {
			return false, ErrCorrupt
		}
		return false, tx.deleteRollup(ids[0])
	}
	if err := tx.advanceRollupEpoch(); err != nil {
		return false, err
	}
	if err := tx.deleteKnowledgeRecord("chronicle-rollup-meta", "erasing"); err != nil {
		return false, err
	}
	return true, nil
}

// The handoff is authorized only by the exact bulk-erasure epoch that selected
// the hour. A stale worker cannot erase a recap created by a later generation.
func (s *Store) resumeDenseChronicleTarget(ctx context.Context, target denseChronicleTarget) (bool, error) {
	worked := false
	err := s.runChronicleStagedErasure(ctx, target.hour, nil, false, func(r bolt.Reader) (bool, error) {
		j, found, err := s.chronicleErasureReader(r)
		if err != nil || !found || !j.Hours || j.Phase != "hours" {
			return false, err
		}
		epoch, err := s.rollupEpochReader(r)
		return epoch == target.epoch, err
	}, &worked)
	return worked && err == nil, err
}

// Resume only a recap intent while the bulk journal is still active. Source,
// meeting, note and capture intents have their own scheduling guards.
func (s *Store) resumePendingBulkChronicle(ctx context.Context) (bool, error) {
	if ctx == nil {
		return false, &storage.StoreError{Code: storage.Invalid}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s == nil || s.state == nil {
		return false, &storage.StoreError{Code: storage.Closed}
	}
	state := s.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed || state.db == nil {
		return false, &storage.StoreError{Code: storage.Closed}
	}
	j, found, err := s.readSourceErasureLocked(ctx)
	if err != nil {
		return false, err
	}
	if !found {
		// A failed admission can leave the in-memory gate set before any
		// intent commits. The exclusive lock proves there is no durable work
		// to recover; a waiting erasure reasserts its gate on lock acquisition.
		state.deletionPending.Store(false)
		return false, nil
	}
	if j.Phase != 17 {
		return false, ErrDeletionPending
	}
	var allowed bool
	var inner error
	err = state.db.View(ctx, func(r bolt.Reader) error {
		var bulk chronicleErasure
		var pending bool
		bulk, pending, inner = s.chronicleErasureReader(r)
		allowed = pending && bulk.Hours && bulk.Phase == "hours"
		return inner
	})
	if inner != nil {
		return false, inner
	}
	if err != nil {
		return false, mapStorePhysicalError(err)
	}
	if !allowed {
		return false, ErrDeletionPending
	}
	_, err = s.runSourceErasureLocked(ctx, &j, nil)
	return err == nil, err
}

func (s *Store) resumeChronicleQuantum(ctx context.Context) (worked, done bool, err error) {
	var target denseChronicleTarget
	err = s.Update(ctx, func(tx *Tx) error {
		_, worked, err = s.chronicleErasureReader(tx.writer)
		if err != nil || !worked {
			done = !worked
			return err
		}
		done, err = tx.resumeChronicleErasureTarget(&target)
		return err
	})
	if errors.Is(err, ErrDeletionPending) {
		worked, err = s.resumePendingBulkChronicle(ctx)
		return worked, false, err
	}
	if errors.Is(err, ErrTransactionBudget) && target.hour != "" {
		worked, err = s.resumeDenseChronicleTarget(ctx, target)
		return worked, false, err
	}
	return worked && err == nil, done, err
}

func (s *Store) eraseChronicles(ctx context.Context, hours bool) error {
	if ctx == nil {
		return &storage.StoreError{Code: storage.Invalid}
	}
	if err := s.beginChronicleErasure(ctx, hours); errors.Is(err, ErrDeletionPending) {
		if _, err := s.resumePendingBulkChronicle(ctx); err != nil {
			return err
		}
		if err := s.beginChronicleErasure(ctx, hours); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	for {
		_, done, err := s.resumeChronicleQuantum(ctx)
		if err != nil || done {
			if err == nil && done && hours {
				s.warmChronicleAcquisition(ctx)
			}
			return err
		}
	}
}

// ResumeChronicleErasure performs one ordinary erase quantum or one bounded
// staged hour deletion. No inference or historical discovery is started.
func (s *Store) ResumeChronicleErasure(ctx context.Context) (worked, more bool, err error) {
	var pending bool
	check := func() error {
		return s.view(ctx, func(reader bolt.Reader) error {
			_, pending, err = s.chronicleErasureReader(reader)
			return err
		})
	}
	err = check()
	if errors.Is(err, ErrDeletionPending) {
		worked, err = s.resumePendingBulkChronicle(ctx)
		if err != nil {
			return false, true, err
		}
		err = check()
		if err != nil || worked || !pending {
			return worked, pending, err
		}
	}
	if err != nil || !pending {
		return false, pending, err
	}
	worked, done, err := s.resumeChronicleQuantum(ctx)
	if err != nil {
		return false, true, err
	}
	if done {
		s.warmChronicleAcquisition(ctx)
		return worked, false, nil
	}
	// Another worker can complete or replace the bulk intent during the
	// handoff. Report whether any intent still exists after a no-op.
	if !worked {
		err = check()
		return false, pending, err
	}
	return true, true, nil
}
