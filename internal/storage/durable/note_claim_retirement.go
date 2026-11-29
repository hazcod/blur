package durable

import (
	"context"
	"slices"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// These limits leave headroom for the bounded source, page, and receipt reads
// and writes in one transaction. Larger layouts need resumable retirement.
const maxRetirementFactPages = 32
const maxRetirementSourcePages = 8
const maxLargeRetirementSourcePages = 128
const maxRetirementSourceChecks = 128
const maxRetirementSourcesPerBatch = 32

// Cap work triggered synchronously by one inference. Larger directories can
// require multiple background passes; the saved source offset wraps.
const maxRetirementScanSteps = 26

func (s *Store) retireSupersededNoteClaims(ctx context.Context, chunk enrich.Chunk, force bool) (bool, error) {
	if len(chunk.Proposals) == 0 || len(chunk.Proposals) > derive.MaxSuggestions {
		return false, nil
	}
	var ids []string
	err := s.view(ctx, func(reader bolt.Reader) error {
		_, found, err := s.noteDocumentSourceReader(reader, chunk.SourceID)
		if err != nil || !found {
			return err // Ordinary observations do not need note maintenance.
		}
		current, err := s.isCurrentNoteSourceReader(reader, chunk.SourceID)
		if err != nil {
			return err
		}
		if !current {
			return enrich.ErrSourceGone
		}
		for _, proposal := range chunk.Proposals {
			id := enrich.EntityID(proposal.Kind, proposal.Name, "sh.blur.notes", "local")
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	retired := false
	for _, id := range ids {
		changed, err := s.retireNoteEntity(ctx, id, force)
		retired = retired || changed
		if err != nil {
			return retired, err
		}
	}
	return retired, nil
}

func (s *Store) retireNoteEntity(ctx context.Context, id string, force bool) (bool, error) {
	retired, origin, wrapped := false, -1, false
	for step := 0; step < maxRetirementScanSteps; step++ {
		changed, start, done, err := s.retireSupersededNoteEntityClaims(ctx, id, force)
		if err != nil {
			return retired, err
		}
		if changed {
			retired = true
			origin, wrapped = -1, false
			continue
		}
		if origin < 0 {
			origin = start
		}
		if done {
			if origin == 0 || wrapped {
				break
			}
			wrapped = true
		}
	}
	return retired, nil
}

func (s *Store) retireSupersededNoteEntityClaims(ctx context.Context, id string, force bool) (bool, int, bool, error) {
	retired, startIndex, done := false, 0, true
	err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return err
		}
		factScanMore := false
		if record.FactPageCount > maxRetirementFactPages {
			retired, factScanMore, err = tx.retireOversizedNoteFactPage(&record)
			if err != nil || retired {
				done = !factScanMore
				return err
			}
		}
		largeSource := record.SourcePageCount > maxRetirementSourcePages && record.SourcePageCount <= maxLargeRetirementSourcePages && record.FactPageCount <= maxRetirementFactPages
		if largeSource && record.LargeSourcePhase == 0 {
			// Start both independent scans at zero. Persist their phase so a
			// restart cannot mistake a partial pass for a complete one.
			record.LargeSourcePhase = 1
			record.LargeSourceDirty = false
			record.ReclaimSourcePage, record.RetireSourceOffset = 0, 0
			if err := tx.putInferredRecord(record, true); err != nil {
				return err
			}
			// The write may migrate legacy inline facts. Never reuse the
			// pre-migration copy for a second metadata or page write.
			record, _, err = s.readInferredRecord(tx.writer, id)
			if err != nil {
				return err
			}
			if record.FactPageCount > maxRetirementFactPages {
				done = false
				return nil
			}
		}
		if largeSource && record.LargeSourcePhase == 1 {
			var more bool
			retired, startIndex, more, err = tx.reclaimSparseInferredSourcePage(record)
			if err != nil || retired || more {
				done = false
				return err
			}
			record, _, err = s.readInferredRecord(tx.writer, id)
			if err != nil {
				return err
			}
			record.LargeSourcePhase = 2
			record.RetireSourceOffset = 0
			done = false
			return tx.putInferredRecord(record, true)
		}
		sourceScanMore := false
		if record.SourcePageCount > maxRetirementSourcePages && !largeSource {
			var more bool
			retired, startIndex, more, err = tx.reclaimSparseInferredSourcePage(record)
			sourceScanMore = more
			if err != nil || retired || record.SourcePageCount > maxLargeRetirementSourcePages && record.FactPageCount <= maxRetirementFactPages {
				done = !more && !factScanMore
				return err
			}
			// The source scan may have persisted its cursor. Reload it before
			// saving fact-page progress in this same transaction.
			record, _, err = s.readInferredRecord(tx.writer, id)
			if err != nil {
				return err
			}
		}
		if record.FactPageCount > maxRetirementFactPages {
			var more bool
			retired, startIndex, more, err = tx.reclaimSparseInferredFactPage(record)
			done = !more && !factScanMore && !sourceScanMore
			return err
		}
		if !force && record.SourcePageCount <= maxRetirementSourcePages && record.FactCount < knowledge.MaxFacts && record.FactPageCount <= maxFactPageReads {
			return nil
		}
		// Determine which sources have any unconfirmed facts. Confirmations in
		// physical pages count just as they do in legacy inline records.
		type claimState struct{ referenced, removable, protected, confirmed bool }
		claims := make(map[string]claimState)
		visit := func(facts []knowledge.Fact) {
			for _, fact := range facts {
				for _, id := range fact.Supersedes {
					state := claims[id]
					state.protected = true
					claims[id] = state
				}
				for _, source := range fact.Sources {
					if source.ID == "" {
						continue
					}
					state := claims[source.ID]
					state.referenced = true
					state.confirmed = state.confirmed || fact.State == knowledge.Confirmed
					// The existing pruner removes whole facts. Preserve shared or
					// authored support until it can prune individual edges.
					state.protected = state.protected || len(fact.Sources) > 1 || len(fact.Supersedes) > 0 || source.UserAuthored || record.SourcePageCount > maxRetirementSourcePages && fact.State != knowledge.Proposed
					state.removable = state.removable || fact.State != knowledge.Confirmed
					claims[source.ID] = state
				}
			}
		}
		visit(record.Entity.Facts)
		factPages := make([]inferredFactPage, 0, record.FactPageCount)
		for pageIndex := 0; pageIndex < record.FactPageCount; pageIndex++ {
			page, err := s.readInferredFactPage(tx.writer, id, pageIndex)
			if err != nil {
				return err
			}
			visit(page.Facts)
			factPages = append(factPages, page)
		}
		sources := slices.Clone(record.Sources)
		sourcePages := make([]inferredSourcePage, 0, record.SourcePageCount)
		for pageIndex := 0; pageIndex < record.SourcePageCount; pageIndex++ {
			page, err := s.readInferredSourcePage(tx.writer, id, pageIndex)
			if err != nil {
				return err
			}
			sources = append(sources, page.Sources...)
			sourcePages = append(sourcePages, page)
		}
		// Some older records linked the same source inline and in overflow.
		// The legacy count may reflect either representation, so leave those
		// links for a dedicated deduplication repair instead of decrementing
		// an ambiguous count and damaging the subject.
		occurrences := make(map[string]int, len(sources))
		for _, sourceID := range sources {
			occurrences[sourceID]++
		}
		start := record.RetireSourceOffset
		if start >= len(sources) {
			start = 0
		}
		startIndex = start
		checked, next := 0, start
		var selected []enrich.Progress
		confirmed := make(map[string]bool)
		for next < len(sources) {
			sourceID := sources[next]
			state := claims[sourceID]
			if occurrences[sourceID] > 1 || state.protected || state.referenced && !state.removable {
				next++
				continue
			}
			if checked == maxRetirementSourceChecks {
				break
			}
			next++
			checked++
			if record.SourcePageCount > maxRetirementSourcePages {
				ref, found, err := s.noteDocumentSourceReader(tx.writer, sourceID)
				if err != nil {
					return err
				}
				if !found {
					continue
				}
				head, live, err := s.noteDocumentReader(tx.writer, ref.ID)
				if err != nil {
					return err
				}
				if !live || head.Revision <= ref.Revision || head.SourceID == sourceID {
					continue
				}
			} else {
				current, err := s.isCurrentNoteSourceReader(tx.writer, sourceID)
				if err != nil {
					return err
				}
				if current {
					continue
				}
			}
			progress, found, err := s.readEnrichmentProgress(tx.writer, sourceID)
			if err != nil {
				return err
			}
			if !found || !slices.Contains(progress.Entities, id) {
				return ErrCorrupt
			}
			// Corrections and dismissals are explicit user decisions. Their
			// suppression receipts and muted facts are retained unchanged.
			if progress.Suppressed {
				continue
			}
			selected = append(selected, progress)
			confirmed[sourceID] = state.confirmed
			if len(selected) == maxRetirementSourcesPerBatch || record.SourcePageCount > maxRetirementSourcePages {
				break
			}
		}
		if len(selected) > 0 {
			// All selected links precede next. Account for links removed from
			// that prefix so the next batch does not rescan current sources.
			removedLinks := 0
			for _, progress := range selected {
				if !confirmed[progress.SourceID] {
					removedLinks++
				}
			}
			record.RetireSourceOffset = next - removedLinks
			if largeSource {
				record.LargeSourceDirty = true
			}
			if record.RetireSourceOffset >= len(sources)-removedLinks {
				record.RetireSourceOffset = 0
			}
			if err := tx.retireNoteSourceBatch(record, factPages, sourcePages, selected, confirmed); err != nil {
				return err
			}
			retired = true
			return nil
		}
		sourceDone := next >= len(sources)
		done = sourceDone && !sourceScanMore
		if sourceDone {
			next = 0
		}
		if largeSource && sourceDone {
			done = !record.LargeSourceDirty
			record.LargeSourcePhase, record.LargeSourceDirty = 0, false
			record.ReclaimSourcePage, record.RetireSourceOffset = 0, 0
			return tx.putInferredRecord(record, true)
		}
		if next != record.RetireSourceOffset {
			record.RetireSourceOffset = next
			return tx.putInferredRecord(record, true)
		}
		return nil
	})
	return retired && err == nil, startIndex, done, err
}
