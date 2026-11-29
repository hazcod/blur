package durable

import (
	"context"
	"slices"
	"strings"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// Each transaction has room for authenticated receipt updates and its journal.
const inferredErasureBatch = 16

func (j sourceErasure) validInferredEntryErasure() bool {
	if !enrich.IsEntityID(j.LibraryID) || j.Phase != 16 || j.SourceID != strings.TrimPrefix(j.LibraryID, "auto-") || j.LibraryStage < 0 || j.LibraryStage > 4 || j.LibraryPage < 0 || j.LibraryRow < 0 {
		return false
	}
	if j.LibraryStage == 0 && (j.LibraryPage != 0 || j.LibraryRow > knowledge.MaxFacts) || j.LibraryStage == 1 && j.LibraryRow > inferredSourcePageSize || j.LibraryStage >= 2 && j.LibraryRow != 0 || j.LibraryStage == 4 && j.LibraryPage != 0 {
		return false
	}
	// Reject fields belonging to another erasure type, including future ones.
	return j == (sourceErasure{SourceID: j.SourceID, Phase: 16, LibraryID: j.LibraryID, LibraryStage: j.LibraryStage, LibraryPage: j.LibraryPage, LibraryRow: j.LibraryRow})
}

// Once the intent commits, the shared erasure gate remains closed until every
// reverse receipt and physical page has been handled, including after restart.
func (s *Store) deleteInferredKnowledgeStaged(ctx context.Context, id string, afterStep func() error) error {
	return s.runInferredKnowledgeErasure(ctx, id, afterStep, false)
}

func (s *Store) resumeInferredKnowledgeErasure(ctx context.Context, id string) error {
	return s.runInferredKnowledgeErasure(ctx, id, nil, true)
}

func (s *Store) runInferredKnowledgeErasure(ctx context.Context, id string, afterStep func() error, resumeOnly bool) error {
	if ctx == nil || !enrich.IsEntityID(id) {
		return enrich.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.state == nil {
		return &storage.StoreError{Code: storage.Closed}
	}
	state := s.state
	if !state.knowledgeMu.TryRLock() {
		return enrich.ErrUnavailable
	}
	defer state.knowledgeMu.RUnlock()
	state.deletionPending.Store(true)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.deletionPending.Store(true)
	if state.closed || state.db == nil {
		return &storage.StoreError{Code: storage.Closed}
	}
	journal, found, err := s.readSourceErasureLocked(ctx)
	if err != nil {
		return err
	}
	durable := found
	defer func() {
		if !durable {
			state.deletionPending.Store(false)
		}
	}()
	if found && journal.LibraryID != id {
		return ErrDeletionPending
	}
	if !found && resumeOnly {
		return nil
	}
	if !found {
		var exists bool
		var readErr error
		err := state.db.View(ctx, func(reader bolt.Reader) error {
			_, exists, readErr = s.readInferredRecord(reader, id)
			return readErr
		})
		if readErr != nil {
			return readErr
		}
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if !exists {
			return enrich.ErrInvalid
		}
		journal = sourceErasure{SourceID: strings.TrimPrefix(id, "auto-"), Phase: 16, LibraryID: id}
		if err := s.updateLocked(ctx, func(tx *Tx) error {
			return tx.PutIndexRecord(erasureNamespace, erasureJournalID, mustJSON(journal))
		}); err != nil {
			return err
		}
		durable = true
	}
	_, err = s.runSourceErasureLocked(ctx, &journal, afterStep)
	return err
}

func (tx *Tx) eraseInferredEntryStep(journal *sourceErasure) (bool, error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	record, found, err := tx.store.readInferredRecord(tx.writer, journal.LibraryID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, ErrCorrupt
	}
	switch journal.LibraryStage {
	case 0, 1:
		var sources []string
		if journal.LibraryStage == 0 {
			sources = record.Sources
		} else {
			if journal.LibraryPage > record.SourcePageCount || journal.LibraryPage == record.SourcePageCount && journal.LibraryRow != 0 {
				return false, ErrCorrupt
			}
			if journal.LibraryPage == record.SourcePageCount {
				journal.LibraryStage, journal.LibraryPage = 2, 0
				return false, nil
			}
			page, err := tx.store.readInferredSourcePage(tx.writer, journal.LibraryID, journal.LibraryPage)
			if err != nil {
				return false, err
			}
			sources = page.Sources
		}
		if journal.LibraryRow > len(sources) {
			return false, ErrCorrupt
		}
		end := min(journal.LibraryRow+inferredErasureBatch, len(sources))
		for _, sourceID := range sources[journal.LibraryRow:end] {
			progress, found, err := tx.store.readEnrichmentProgress(tx.writer, sourceID)
			if err != nil {
				return false, err
			}
			if !found {
				return false, ErrCorrupt
			}
			if !slices.Contains(progress.Entities, journal.LibraryID) {
				// Older stores may contain the same source both inline and in
				// an overflow page. Its first visit already removed this entry.
				if progress.Suppressed {
					continue
				}
				return false, ErrCorrupt
			}
			progress.Entities = removeString(progress.Entities, journal.LibraryID)
			progress.Suppressed = true
			if err := tx.putEnrichmentProgress(progress); err != nil {
				return false, err
			}
		}
		journal.LibraryRow = end
		if end == len(sources) {
			journal.LibraryRow = 0
			if journal.LibraryStage == 0 {
				journal.LibraryStage = 1
			} else {
				journal.LibraryPage++
			}
		}
	case 2, 3:
		count, namespace := record.FactPageCount, inferredFactPageNS
		if journal.LibraryStage == 3 {
			count, namespace = record.SourcePageCount, inferredSourcePageNS
		}
		if journal.LibraryPage > count {
			return false, ErrCorrupt
		}
		end := min(journal.LibraryPage+inferredErasureBatch, count)
		for page := journal.LibraryPage; page < end; page++ {
			if err := tx.deleteInferredIndex(namespace, inferredPageID(journal.LibraryID, page)); err != nil {
				return false, err
			}
		}
		journal.LibraryPage = end
		if end == count {
			journal.LibraryStage++
			journal.LibraryPage = 0
		}
	case 4:
		if err := tx.deleteInferredRecordMetadata(record); err != nil {
			return false, err
		}
		return true, nil
	default:
		return false, ErrCorrupt
	}
	return false, nil
}
