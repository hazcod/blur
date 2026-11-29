package durable

import (
	"slices"
	"time"
)

func copySourceRecapProgress(dst, src *sourceErasure) {
	dst.RecapOwner, dst.RecapHour, dst.RecapZone = src.RecapOwner, src.RecapHour, src.RecapZone
	dst.RecapAfter, dst.RecapLinks, dst.RecapIndex, dst.RecapStage = src.RecapAfter, src.RecapLinks, src.RecapIndex, src.RecapStage
}

func clearSourceRecapProgress(j *sourceErasure) { copySourceRecapProgress(j, &sourceErasure{}) }

// Source erasure owns the exclusive gate and its parent journal throughout.
// A recap is a child cursor, including when this step is called for a capture
// part or range; no public transaction or second journal is nested here.
func (tx *Tx) eraseSourceChroniclesStep(j *sourceErasure) (bool, error) {
	if j.RecapHour == "" {
		done, err := tx.removeRollupsForSourceLimit(j.SourceID, 1)
		if err != nil || !done {
			return false, err
		}
		root, found, err := tx.migrateChronicleLinks(j.SourceID)
		if err != nil || !found {
			return !found, err
		}
		summary, found, err := tx.readChronicleForErasure(root.Head)
		if err != nil {
			return false, err
		}
		if !found || !slices.Contains(summary.DependencyIDs(), j.SourceID) {
			return false, ErrCorrupt
		}
		_, zone := tx.store.rollupLocation()
		if err := tx.advanceChronicleGenerationEpoch(summary.HourID); err != nil {
			return false, err
		}
		j.RecapOwner, j.RecapHour, j.RecapZone = j.SourceID, summary.HourID, zone
		return false, nil
	}
	if j.RecapOwner != j.SourceID {
		return false, ErrCorrupt
	}
	if j.RecapStage == 0 {
		_, ready, err := tx.eraseChronicleProjectionStep(j)
		if err != nil || !ready {
			return false, err
		}
		j.RecapStage, j.RecapIndex = 1, 0
		return false, nil
	}
	summary, found, err := tx.readChronicleForErasure(j.RecapHour)
	if err != nil {
		return false, err
	}
	if !found || !slices.Contains(summary.DependencyIDs(), j.SourceID) {
		return false, ErrCorrupt
	}
	loc, err := time.LoadLocation(j.RecapZone)
	if err != nil {
		return false, ErrCorrupt
	}
	switch j.RecapStage {
	case 1:
		ids := chronicleCoveringRollupIDs(summary.Start, loc)
		if j.RecapIndex > len(ids) {
			return false, ErrCorrupt
		}
		if j.RecapIndex == len(ids) {
			j.RecapStage, j.RecapIndex = 2, 0
			return false, nil
		}
		if err := tx.invalidateOneRollupForHour(summary.Start, ids[j.RecapIndex]); err != nil {
			return false, err
		}
		j.RecapIndex++
		return false, nil
	case 2:
		ids := chronicleDirtyRollupIDs(summary.Start, loc)
		if j.RecapIndex > len(ids) {
			return false, ErrCorrupt
		}
		if j.RecapIndex == len(ids) {
			j.RecapStage, j.RecapIndex = 3, 0
			return false, nil
		}
		if err := tx.markRollupDirty(ids[j.RecapIndex], j.RecapZone); err != nil {
			return false, err
		}
		j.RecapIndex++
		return false, nil
	case 3:
		if err := tx.removeChronicleCatalog(summary); err != nil {
			return false, err
		}
		clearSourceRecapProgress(j)
		return false, nil
	default:
		return false, ErrCorrupt
	}
}
