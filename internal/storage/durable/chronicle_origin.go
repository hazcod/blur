package durable

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// These methods are for trusted in-process acquisitions. A receipt must be
// obtained before reading the content and kept unchanged across retries.
// Ineligible provenance never prevents the source or sighting from being saved.
func (s *Store) PutObservationAtWithChronicleOrigin(ctx context.Context, observation capture.SanitizedObservation, at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
	return s.saveObservationWithChronicleOrigin(ctx, observation, at, receipt, true)
}

func (s *Store) RecordObservationSightingWithChronicleOrigin(ctx context.Context, observation capture.SanitizedObservation, at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
	return s.saveObservationWithChronicleOrigin(ctx, observation, at, receipt, false)
}

func (s *Store) saveObservationWithChronicleOrigin(ctx context.Context, observation capture.SanitizedObservation, at time.Time, receipt chronicle.AcquisitionReceipt, first bool) (bool, error) {
	return s.saveObservationWithOriginWriter(ctx, observation, at, receipt, first, (*Tx).recordChronicleOrigin)
}

func (s *Store) saveObservationWithOriginWriter(ctx context.Context, observation capture.SanitizedObservation, at time.Time, receipt chronicle.AcquisitionReceipt, first bool, writeOrigin func(*Tx, string, time.Time, chronicle.AcquisitionReceipt) (bool, error)) (bool, error) {
	if first && ctx != nil {
		// Match PutObservationAt: this transaction only appends an immutable
		// source and its visit metadata, without modifying topic authority.
		ctx = context.WithValue(ctx, topicSafeAppendKey{}, true)
	}
	var eligible, originAttempted, warmed bool
	var next chronicle.AcquisitionReceipt
	var nextSequence uint64
	err := s.Update(ctx, func(tx *Tx) error {
		var err error
		if first {
			err = tx.PutObservationAt(observation, at)
		} else {
			err = tx.recordObservationSighting(observation, at)
		}
		if err != nil {
			return err
		}
		originAttempted = true
		eligible, err = writeOrigin(tx, observation.ContentID(), at, receipt)
		if err != nil {
			return err
		}
		// This receipt is only for a later acquisition, never for this visit.
		// Reuse the existing write transaction so capture and Close never wait
		// for an additional asynchronous storage reader.
		next, err = tx.store.chronicleAcquisitionReceiptReader(tx.writer, time.Now().UTC().Round(0))
		if err != nil {
			// Optional cache warming must not make an otherwise successful
			// capture depend on unrelated recap metadata.
			return nil
		}
		nextSequence = tx.store.state.chronicleOriginSequence.Add(1)
		warmed = nextSequence != 0
		return nil
	})
	if err != nil && originAttempted && errors.Is(err, ErrTransactionBudget) {
		// The failed transaction rolled back. Preserve ordinary capture even if
		// adding provenance exceeded its remaining transaction budget.
		if first {
			err = s.PutObservationAt(ctx, observation, at)
		} else {
			err = s.RecordObservationSighting(ctx, observation, at)
		}
		return false, err
	}
	if err != nil {
		return false, err
	}
	if warmed {
		s.publishChronicleAcquisition(next, nextSequence)
	}
	return eligible, nil
}

func (tx *Tx) recordChronicleOrigin(id string, at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if err := tx.checkLocked(); err != nil {
		return false, tx.failLocked(err)
	}
	// A local receipt cannot establish causality for a remotely imported visit.
	if tx.importedObservation {
		return false, nil
	}
	hour := observationTimelineHourID(at)
	if !validCaptureTime(receipt.NotBefore) || at.Before(receipt.NotBefore) || observationTimelineHourID(receipt.NotBefore) != hour || receipt.Generation.HourID != hour || receipt.Generation.Store != tx.store.state.storeID {
		return false, nil
	}
	journal, pending, err := tx.store.chronicleErasureReader(tx.writer)
	if err != nil {
		return false, err
	}
	if pending && journal.Hours {
		return false, nil
	}
	current, err := tx.store.chronicleGenerationReceiptReader(tx.writer, hour)
	if err != nil {
		return false, err
	}
	if current != receipt.Generation {
		return false, nil
	}
	global, err := tx.store.chronicleExplicitErasureEpochReader(tx.writer, "all")
	if err != nil {
		return false, err
	}
	local, err := tx.store.chronicleExplicitErasureEpochReader(tx.writer, hour)
	if err != nil {
		return false, err
	}
	if global != receipt.ExplicitGlobal || local != receipt.ExplicitHour {
		return false, nil
	}
	key := sightingHourKey(id, hour)
	encoded, found, err := tx.readIndexValueLocked(observationSightingNS, key, maxSightingHourBytes)
	if err != nil {
		return false, err
	}
	var node observationSightingHour
	if found {
		node, err = decodeSightingHour(encoded, hour)
		clear(encoded)
		if err != nil {
			return false, err
		}
	} else {
		// Only the initial capture lacks an existing visit node. Later visits
		// must have been installed by recordObservationSighting above.
		first, err := tx.store.observationCapturedAtReader(tx.writer, id)
		if err != nil {
			return false, err
		}
		if !at.Equal(first) {
			return false, ErrCorrupt
		}
		ref, exists, err := tx.readIndexValueLocked(observationTimelineSourceNS, id, 64)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, ErrCorrupt
		}
		node.Page = string(ref)
		clear(ref)
		refHour, _, err := parseObservationTimelinePageID(node.Page)
		if err != nil || refHour != hour {
			return false, ErrCorrupt
		}
		head, exists, err := tx.readIndexValueLocked(observationSightingNS, id, 64)
		if err != nil {
			return false, err
		}
		if exists {
			node.Previous = string(head)
			clear(head)
			if !validChronicleHourID(node.Previous) || node.Previous == hour {
				return false, ErrCorrupt
			}
		}
		node.Times = []int64{at.UnixNano()}
		if err := tx.changeSightingMonthLocked(id, at, false); err != nil {
			return false, err
		}
		if err := tx.putIndexValueLocked(observationSightingNS, id, []byte(hour)); err != nil {
			return false, err
		}
	}
	n := at.UnixNano()
	i := sort.Search(len(node.Times), func(i int) bool { return node.Times[i] >= n })
	if i == len(node.Times) || node.Times[i] != n {
		return false, ErrCorrupt
	}
	if node.Origin != nil && node.Origin.Global == global && node.Origin.Hour == local && node.Origin.At >= n {
		return true, nil
	}
	node.Origin = &sightingOrigin{At: n, Global: global, Hour: local}
	encoded, err = json.Marshal(node)
	if err != nil || len(encoded) > maxSightingHourBytes {
		clear(encoded)
		return false, ErrTransactionBudget
	}
	defer clear(encoded)
	if err := tx.putIndexValueLocked(observationSightingNS, key, encoded); err != nil {
		return false, err
	}
	return true, nil
}

// ChronicleObservationOrigin returns only a tagged actual visit whose explicit
// deletion epochs still match. Untagged and erased sources are not eligible.
func (s *Store) ChronicleObservationOrigin(ctx context.Context, id string, at time.Time) (time.Time, bool, error) {
	if ctx == nil || !validHash(id) || !validCaptureTime(at) {
		return time.Time{}, false, &storage.StoreError{Code: storage.Invalid}
	}
	hour := observationTimelineHourID(at)
	var visit time.Time
	err := s.view(ctx, func(r bolt.Reader) error {
		journal, pending, err := s.chronicleErasureReader(r)
		if err != nil {
			return err
		}
		if pending && journal.Hours {
			return chronicle.ErrGenerationSuperseded
		}
		key := s.logicalKey(groupRecord, kindObservation, "", id)
		live, err := r.Has(key)
		clear(key)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if !live {
			return nil
		}
		encoded, found, err := s.readIndexValueReader(r, observationSightingNS, sightingHourKey(id, hour), maxSightingHourBytes)
		if err != nil || !found {
			return err
		}
		node, err := decodeSightingHour(encoded, hour)
		clear(encoded)
		if err != nil || node.Origin == nil {
			return err
		}
		global, err := s.chronicleExplicitErasureEpochReader(r, "all")
		if err != nil {
			return err
		}
		local, err := s.chronicleExplicitErasureEpochReader(r, hour)
		if err != nil {
			return err
		}
		if node.Origin.Global == global && node.Origin.Hour == local {
			visit = time.Unix(0, node.Origin.At).UTC()
		}
		return nil
	})
	if err != nil {
		return time.Time{}, false, err
	}
	return visit, !visit.IsZero(), nil
}
