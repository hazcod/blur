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
const maxRetirementSourceChecks = 128

// At most 640 links fit the directory limits; one partial pass plus a full
// wrap therefore takes no more than six bounded transactions.
const maxRetirementScanSteps = 6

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
		origin, wrapped := -1, false
		for step := 0; step < maxRetirementScanSteps; step++ {
			changed, start, done, err := s.retireSupersededNoteEntityClaims(ctx, id, force)
			if err != nil {
				return retired, err
			}
			if changed {
				retired = true
				break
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
		if (!force && record.FactCount < knowledge.MaxFacts) || record.FactPageCount > maxRetirementFactPages || record.SourcePageCount > maxRetirementSourcePages {
			return nil
		}
		// Determine which sources have any unconfirmed facts. Confirmations in
		// physical pages count just as they do in legacy inline records.
		type claimState struct{ referenced, removable, protected bool }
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
					// The existing pruner removes whole facts. Preserve shared or
					// authored support until it can prune individual edges.
					state.protected = state.protected || len(fact.Sources) > 1 || source.UserAuthored
					state.removable = state.removable || fact.State != knowledge.Confirmed
					claims[source.ID] = state
				}
			}
		}
		visit(record.Entity.Facts)
		for pageIndex := 0; pageIndex < record.FactPageCount; pageIndex++ {
			page, err := s.readInferredFactPage(tx.writer, id, pageIndex)
			if err != nil {
				return err
			}
			visit(page.Facts)
		}
		sources := slices.Clone(record.Sources)
		for pageIndex := 0; pageIndex < record.SourcePageCount; pageIndex++ {
			page, err := s.readInferredSourcePage(tx.writer, id, pageIndex)
			if err != nil {
				return err
			}
			sources = append(sources, page.Sources...)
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
			current, err := s.isCurrentNoteSourceReader(tx.writer, sourceID)
			if err != nil {
				return err
			}
			if current {
				continue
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
			one := progress
			one.Entities = []string{id}
			kept, err := tx.pruneInferredClaims(one, true)
			if err != nil {
				return err
			}
			if err := tx.compactInferredFactPages(id); err != nil {
				return err
			}
			if len(kept) == 0 {
				progress.Entities = removeString(progress.Entities, id)
				if err := tx.putEnrichmentProgress(progress); err != nil {
					return err
				}
			}
			retired = true
			return nil // One source per transaction keeps work bounded.
		}
		done = next >= len(sources)
		if done {
			next = 0
		}
		if next != record.RetireSourceOffset {
			record.RetireSourceOffset = next
			return tx.putInferredRecord(record, true)
		}
		return nil
	})
	return retired && err == nil, startIndex, done, err
}
