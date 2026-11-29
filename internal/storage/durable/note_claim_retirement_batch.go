package durable

import (
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

// retireNoteSourceBatch removes only already-validated, obsolete unconfirmed
// claims. Claims, source links and reverse receipts change in one transaction.
func (tx *Tx) retireNoteSourceBatch(record inferredRecord, factPages []inferredFactPage, sourcePages []inferredSourcePage, selected []enrich.Progress, confirmed map[string]bool) error {
	id := record.Entity.ID
	retiring := make(map[string]bool, len(selected))
	for _, progress := range selected {
		retiring[progress.SourceID] = true
	}
	removedFacts, factCount := 0, 0
	filterFacts := func(facts []knowledge.Fact) []knowledge.Fact {
		kept := facts[:0]
		for _, fact := range facts {
			factCount++
			remove := len(fact.Sources) == 1 && !fact.Sources[0].UserAuthored && retiring[fact.Sources[0].ID] && fact.State != knowledge.Confirmed
			if remove {
				removedFacts++
				continue
			}
			kept = append(kept, fact)
		}
		clear(facts[len(kept):])
		return kept
	}
	record.Entity.Facts = filterFacts(record.Entity.Facts)
	for index := range factPages {
		page := &factPages[index]
		before := len(page.Facts)
		page.Facts = filterFacts(page.Facts)
		if len(page.Facts) == before {
			continue
		}
		encoded := mustJSON(*page)
		err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, page.Index), encoded)
		clear(encoded)
		if err != nil {
			return err
		}
	}
	if factCount != record.FactCount || removedFacts > record.FactCount {
		return ErrCorrupt
	}
	record.FactCount -= removedFacts
	removeLink := func(sourceID string) bool { return retiring[sourceID] && !confirmed[sourceID] }
	removedLinks := 0
	filterSources := func(sources []string) []string {
		kept := sources[:0]
		for _, sourceID := range sources {
			if removeLink(sourceID) {
				removedLinks++
				continue
			}
			kept = append(kept, sourceID)
		}
		clear(sources[len(kept):])
		return kept
	}
	record.Sources = filterSources(record.Sources)
	for index := range sourcePages {
		page := &sourcePages[index]
		before := len(page.Sources)
		page.Sources = filterSources(page.Sources)
		if len(page.Sources) == before {
			continue
		}
		encoded := mustJSON(*page)
		err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, page.Index), encoded)
		clear(encoded)
		if err != nil {
			return err
		}
	}
	if removedLinks > record.SourceCount {
		return ErrCorrupt
	}
	record.SourceCount -= removedLinks
	if record.FactCount == 0 && record.SourceCount == 0 {
		if err := tx.deleteInferredRecord(record); err != nil {
			return err
		}
	} else {
		if removedLinks > 0 {
			if err := rotateInferredSourceCursor(&record); err != nil {
				return err
			}
		}
		if removedFacts > 0 {
			if err := rotateInferredFactCursor(&record); err != nil {
				return err
			}
		}
		if record.SourceCount == 0 {
			record.Entity.Inference = nil
		}
		if err := tx.putInferredRecord(record, true); err != nil {
			return err
		}
		if err := tx.compactInferredFactPages(id); err != nil {
			return err
		}
	}
	for _, progress := range selected {
		if confirmed[progress.SourceID] {
			continue
		}
		progress.Entities = removeString(progress.Entities, id)
		if err := tx.putEnrichmentProgress(progress); err != nil {
			return err
		}
	}
	return nil
}
