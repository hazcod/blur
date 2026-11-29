package durable

import (
	"reflect"

	"github.com/hazcod/blur/internal/knowledge"
)

// compactInferredFactPages packs a bounded version-1 subject without changing
// fact order or provenance. It runs in the retirement transaction so readers
// observe either the old layout or the complete new layout, never a mixture.
func (tx *Tx) compactInferredFactPages(id string) error {
	record, found, err := tx.store.readInferredRecord(tx.writer, id)
	if err != nil || !found {
		return err
	}
	if record.FactPagesVersion != 1 || record.FactPageCount > maxRetirementFactPages {
		return nil
	}
	old := make([]inferredFactPage, 0, record.FactPageCount)
	packed := make([]inferredFactPage, 0, record.FactPageCount)
	count := len(record.Entity.Facts)
	for index := 0; index < record.FactPageCount; index++ {
		page, err := tx.store.readInferredFactPage(tx.writer, id, index)
		if err != nil {
			return err
		}
		old = append(old, page)
		for _, fact := range page.Facts {
			count++
			if len(packed) == 0 || len(packed[len(packed)-1].Facts) == inferredFactPageSize {
				packed = append(packed, inferredFactPage{EntityID: id, Index: len(packed), Facts: []knowledge.Fact{}})
			}
			last := &packed[len(packed)-1]
			last.Facts = append(last.Facts, fact)
			encoded := mustJSON(*last)
			size := len(encoded)
			clear(encoded)
			if size <= inferredFactPageBytes {
				continue
			}
			last.Facts = last.Facts[:len(last.Facts)-1]
			if len(last.Facts) == 0 {
				return ErrCorrupt
			}
			packed = append(packed, inferredFactPage{EntityID: id, Index: len(packed), Facts: []knowledge.Fact{fact}})
			encoded = mustJSON(packed[len(packed)-1])
			size = len(encoded)
			clear(encoded)
			if size > inferredFactPageBytes {
				return ErrCorrupt
			}
		}
	}
	if count != record.FactCount {
		return ErrCorrupt
	}
	if reflect.DeepEqual(old, packed) {
		return nil
	}
	for _, page := range packed {
		encoded := mustJSON(page)
		err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, page.Index), encoded)
		clear(encoded)
		if err != nil {
			return err
		}
	}
	for index := len(packed); index < len(old); index++ {
		if err := tx.deleteInferredIndex(inferredFactPageNS, inferredPageID(id, index)); err != nil {
			return err
		}
	}
	record.FactPageCount = len(packed)
	if err := rotateInferredFactCursor(&record); err != nil {
		return err
	}
	return tx.putInferredRecord(record, true)
}
