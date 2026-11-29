package durable

import (
	"slices"

	"github.com/hazcod/blur/internal/knowledge"
)

// retireOversizedNoteFactPage removes only obsolete, single-source proposed
// facts. Links and receipts stay in place for correction authority and erasure;
// the ordinary retirement pass can later decide whether those links are safe to
// remove after examining the entire bounded subject.
func (tx *Tx) retireOversizedNoteFactPage(record *inferredRecord) (changed, more bool, err error) {
	if record.RetireFactEpoch != record.FactCursorEpoch || record.RetireFactPage >= record.FactPageCount {
		record.RetireFactPage = 0
		record.RetireFactEpoch = record.FactCursorEpoch
	}
	index := record.RetireFactPage
	page, err := tx.store.readInferredFactPage(tx.writer, record.Entity.ID, index)
	if err != nil {
		return false, false, err
	}
	eligible := make(map[string]bool)
	checked := make(map[string]bool)
	kept := page.Facts[:0]
	removed := 0
	for _, fact := range page.Facts {
		remove := false
		if fact.State == knowledge.Proposed && len(fact.Sources) == 1 && !fact.Sources[0].UserAuthored && fact.Sources[0].ID != "" && len(fact.Supersedes) == 0 {
			id := fact.Sources[0].ID
			if !checked[id] {
				checked[id] = true
				ref, found, err := tx.store.noteDocumentSourceReader(tx.writer, id)
				if err != nil {
					return false, false, err
				}
				if found {
					head, live, err := tx.store.noteDocumentReader(tx.writer, ref.ID)
					if err != nil {
						return false, false, err
					}
					if live && head.Revision > ref.Revision && head.SourceID != id {
						progress, found, err := tx.store.readEnrichmentProgress(tx.writer, id)
						if err != nil {
							return false, false, err
						}
						if !found || !slices.Contains(progress.Entities, record.Entity.ID) {
							return false, false, ErrCorrupt
						}
						eligible[id] = !progress.Suppressed
					}
				}
			}
			remove = eligible[id]
		}
		if remove {
			removed++
		} else {
			kept = append(kept, fact)
		}
	}
	record.RetireFactPage = index + 1
	more = record.RetireFactPage < record.FactPageCount
	if !more {
		record.RetireFactPage = 0
	}
	if removed > 0 {
		if removed > record.FactCount {
			return false, false, ErrCorrupt
		}
		clear(page.Facts[len(kept):])
		page.Facts = kept
		encoded := mustJSON(page)
		err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(record.Entity.ID, index), encoded)
		clear(encoded)
		if err != nil {
			return false, false, err
		}
		record.FactCount -= removed
		if err := rotateInferredFactCursor(record); err != nil {
			return false, false, err
		}
		record.RetireFactEpoch = record.FactCursorEpoch
	}
	if err := tx.putInferredRecord(*record, true); err != nil {
		return false, false, err
	}
	return removed > 0, more, nil
}
