package durable

import "github.com/hazcod/blur/internal/knowledge"

// Leave headroom for source, name, and receipt work in the same transaction.
// Larger legacy layouts remain readable in place until staged migration exists.
const maxAtomicLegacyOverflowPages = 32

// migrateInlineInferredFacts prepends the old inline facts to existing pages.
// Reading and shifting pages from the end preserves their order and prevents a
// just-appended overflow fact from being overwritten during conversion.
func (tx *Tx) migrateInlineInferredFacts(record *inferredRecord, existed bool) error {
	id := record.Entity.ID
	var prefix []inferredFactPage
	for _, fact := range record.Entity.Facts {
		if len(prefix) == 0 || len(prefix[len(prefix)-1].Facts) == inferredFactPageSize {
			prefix = append(prefix, inferredFactPage{EntityID: id, Index: len(prefix), Facts: []knowledge.Fact{}})
		}
		last := &prefix[len(prefix)-1]
		last.Facts = append(last.Facts, fact)
		encoded := mustJSON(*last)
		size := len(encoded)
		clear(encoded)
		if size > inferredFactPageBytes {
			last.Facts = last.Facts[:len(last.Facts)-1]
			if len(last.Facts) == 0 {
				return nil // Keep the authenticated legacy layout unchanged.
			}
			prefix = append(prefix, inferredFactPage{EntityID: id, Index: len(prefix), Facts: []knowledge.Fact{fact}})
			encoded = mustJSON(prefix[len(prefix)-1])
			size = len(encoded)
			clear(encoded)
			if size > inferredFactPageBytes {
				return nil
			}
		}
	}
	overflow := make([]inferredFactPage, record.FactPageCount)
	for page := range overflow {
		stored, err := tx.store.readInferredFactPage(tx.writer, id, page)
		if err != nil {
			return err
		}
		stored.Index += len(prefix)
		encoded := mustJSON(stored)
		size := len(encoded)
		clear(encoded)
		if size > inferredFactPageBytes {
			return nil
		}
		overflow[page] = stored
	}
	for page := len(overflow) - 1; page >= 0; page-- {
		stored := overflow[page]
		encoded := mustJSON(stored)
		err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, stored.Index), encoded)
		clear(encoded)
		if err != nil {
			return err
		}
	}
	for _, page := range prefix {
		encoded := mustJSON(page)
		err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, page.Index), encoded)
		clear(encoded)
		if err != nil {
			return err
		}
	}
	record.Entity.Facts = nil
	record.FactPageCount += len(prefix)
	record.FactPagesVersion = 1
	if existed {
		return rotateInferredFactCursor(record)
	}
	return nil
}
