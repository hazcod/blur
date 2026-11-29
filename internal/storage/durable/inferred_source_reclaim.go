package durable

import "slices"

// reclaimSparseInferredSourcePage reads at most eight candidate pages plus the
// tail. It atomically moves distinct tail links into a compatible page; links
// and receipts remain intact. Source pages have no positional continuation, though
// packing may change the order of the activity preview.
func (tx *Tx) reclaimSparseInferredSourcePage(record inferredRecord) (changed bool, start int, more bool, err error) {
	start = record.ReclaimSourcePage
	if start >= record.SourcePageCount {
		start = 0
	}
	last := record.SourcePageCount - 1
	tail, err := tx.store.readInferredSourcePage(tx.writer, record.Entity.ID, last)
	if err != nil {
		return false, start, false, err
	}
	end := min(start+maxRetirementSourcePages, record.SourcePageCount)
	candidate := -1
	if len(tail.Sources) == 0 {
		candidate = last
	} else {
		for index := start; index < end && index < last; index++ {
			page, err := tx.store.readInferredSourcePage(tx.writer, record.Entity.ID, index)
			if err != nil {
				return false, start, false, err
			}
			space := inferredSourcePageSize - len(page.Sources)
			if space == 0 {
				continue
			}
			var remaining []string
			moved := 0
			for _, sourceID := range tail.Sources {
				if moved < space && !slices.Contains(page.Sources, sourceID) {
					page.Sources = append(page.Sources, sourceID)
					moved++
				} else {
					remaining = append(remaining, sourceID)
				}
			}
			if moved == 0 {
				continue // Preserve legacy duplicate links in separate pages.
			}
			slices.Sort(page.Sources)
			encoded := mustJSON(page)
			err = tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(record.Entity.ID, index), encoded)
			clear(encoded)
			if err != nil {
				return false, start, false, err
			}
			tail.Sources = remaining

			candidate = index
			break
		}
	}
	if candidate >= 0 {
		if len(tail.Sources) == 0 {
			if err := tx.deleteInferredIndex(inferredSourcePageNS, inferredPageID(record.Entity.ID, last)); err != nil {
				return false, start, false, err
			}
			record.SourcePageCount--
		} else {
			encoded := mustJSON(tail)
			err = tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(record.Entity.ID, last), encoded)
			clear(encoded)
			if err != nil {
				return false, start, false, err
			}
		}
		// The retirement cursor wraps; links moved behind it are revisited on
		// the next pass without repeatedly rescanning a long protected prefix.
		record.ReclaimSourcePage = candidate
		if record.ReclaimSourcePage >= record.SourcePageCount {
			record.ReclaimSourcePage = 0
		}
		if err := rotateInferredSourceCursor(&record); err != nil {
			return false, start, false, err
		}
		if err := tx.putInferredRecord(record, true); err != nil {
			return false, start, false, err
		}
		return true, start, record.SourcePageCount > maxRetirementSourcePages, nil
	}

	more = end < record.SourcePageCount
	if !more {
		end = 0
	}
	if end != record.ReclaimSourcePage {
		record.ReclaimSourcePage = end
		if err := tx.putInferredRecord(record, true); err != nil {
			return false, start, false, err
		}
	}
	return false, start, more, nil
}
