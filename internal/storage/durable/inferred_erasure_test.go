package durable

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"testing"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestDeleteInferredEntrySuppressesEveryOverflowReceipt(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xa9), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	var sources []string
	for i := 0; i < 145; i++ {
		text := fmt.Sprintf("Atlas and Beacon record fact %d.", i)
		chunk := enrichmentFixture(t, s, "work.example", text,
			derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text},
			derive.Proposal{Kind: knowledge.Project, Name: "Beacon", Fact: text})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(i, err)
		}
		sources = append(sources, chunk.SourceID)
	}
	atlas := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	beacon := enrich.EntityID(knowledge.Project, "Beacon", "chat.app", "work.example")
	if err := s.DeleteInferredKnowledge(ctx, atlas); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetInferredKnowledge(ctx, atlas); err != nil || found {
		t.Fatalf("deleted entry visible: found=%t err=%v", found, err)
	}
	if _, found, err := s.GetInferredKnowledge(ctx, beacon); err != nil || !found {
		t.Fatalf("shared entry lost: found=%t err=%v", found, err)
	}
	for _, source := range sources {
		progress, found, err := s.GetEnrichmentProgress(ctx, source)
		if err != nil || !found || !progress.Suppressed || slices.Contains(progress.Entities, atlas) || !slices.Contains(progress.Entities, beacon) {
			t.Fatalf("invalid reverse receipt: source=%s found=%t err=%v progress=%+v", source, found, err, progress)
		}
		if _, found, err := s.GetObservation(ctx, source); err != nil || !found {
			t.Fatalf("source evidence lost: found=%t err=%v", found, err)
		}
	}
	if err := s.DeleteObservationRecord(ctx, sources[len(sources)-1]); err != nil {
		t.Fatalf("source erasure encountered a dangling entity: %v", err)
	}
}

func TestInferredEntryErasureRecoversEveryStage(t *testing.T) {
	for _, stop := range []int{0, 1, 2, 4} {
		t.Run(fmt.Sprint(stop), func(t *testing.T) {
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, byte(0x90+stop))
			s, err := OpenDurable(path, key, CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			var sources []string
			for i := 0; i < 145; i++ {
				text := fmt.Sprintf("Atlas evidence %d.", i)
				chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
				if err := s.ApplyEnrichment(ctx, chunk); err != nil {
					t.Fatal(i, err)
				}
				sources = append(sources, chunk.SourceID)
			}
			id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
			interrupted := errors.New("interrupt after committed batch")
			err = s.deleteInferredKnowledgeStaged(ctx, id, func() error {
				journal, found, err := s.readSourceErasureLocked(ctx)
				if err != nil || !found {
					t.Fatal(found, err)
				}
				if journal.LibraryStage == stop && (stop == 4 || stop == 2 && journal.LibraryPage > 0 || stop < 2 && journal.LibraryRow > 0) {
					return interrupted
				}
				return nil
			})
			if !errors.Is(err, interrupted) {
				t.Fatalf("did not interrupt stage %d: %v", stop, err)
			}
			if _, _, err := s.GetInferredKnowledge(ctx, id); !errors.Is(err, ErrDeletionPending) {
				t.Fatalf("partial entry was readable: %v", err)
			}
			if err := s.DeleteObservationRecord(ctx, sources[0]); !errors.Is(err, ErrDeletionPending) {
				t.Fatalf("unrelated deletion crossed pending entry erasure: %v", err)
			}
			if err := s.DeleteObservationRecord(ctx, id[len("auto-"):]); !errors.Is(err, ErrDeletionPending) {
				t.Fatalf("source deletion resumed a Library journal with the same digest: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal("recovery failed", err)
			}
			if _, found, err := s.GetInferredKnowledge(ctx, id); err != nil || found {
				t.Fatalf("entry survived recovery: found=%t err=%v", found, err)
			}
			for _, source := range sources {
				progress, found, err := s.GetEnrichmentProgress(ctx, source)
				if err != nil || !found || !progress.Suppressed || slices.Contains(progress.Entities, id) {
					t.Fatalf("receipt not recovered: found=%t err=%v progress=%+v", found, err, progress)
				}
				if _, found, err := s.GetObservation(ctx, source); err != nil || !found {
					t.Fatalf("source lost: found=%t err=%v", found, err)
				}
			}
		})
	}
}

func TestInferredEntryErasureBatchesPhysicalPages(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x99), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	const pages = 1100 // More than one transaction's total operation budget.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactPageCount: pages}, false)
	}); err != nil {
		t.Fatal(err)
	}
	for start := 0; start < pages; start += 32 {
		if err := s.Update(ctx, func(tx *Tx) error {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			for n := start; n < min(start+32, pages); n++ {
				if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, n), mustJSON(inferredFactPage{EntityID: id, Index: n, Facts: []knowledge.Fact{}})); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteInferredKnowledge(ctx, id); err != nil {
		t.Fatal("large page set could not be erased in bounded steps", err)
	}
	if err := s.view(ctx, func(reader bolt.Reader) error {
		for _, page := range []int{0, 1023, pages - 1} {
			_, found, err := s.readIndexValueReader(reader, inferredFactPageNS, inferredPageID(id, page), inferredFactPageBytes)
			if err != nil || found {
				return fmt.Errorf("page %d remains: found=%t err=%v", page, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInferredEntryErasureRecoversPartiallyDeletedSourcePages(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x95)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	var sources []string
	// Sparse pages can remain after individual sources have been erased.
	for i := 0; i < 17; i++ {
		chunk := enrichmentFixture(t, s, "work.example", fmt.Sprintf("Atlas source %d.", i))
		sources = append(sources, chunk.SourceID)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, SourceCount: len(sources), SourcePageCount: len(sources)}
		if err := tx.putInferredRecord(record, false); err != nil {
			return err
		}
		for i, source := range sources {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{source}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
			progress := enrich.Progress{SourceID: source, ModelKey: enrich.ModelKey("sparse-source-pages"), Complete: true, Entities: []string{id}}
			if err := tx.putEnrichmentProgress(progress); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("interrupt source-page deletion")
	err = s.deleteInferredKnowledgeStaged(ctx, id, func() error {
		journal, found, err := s.readSourceErasureLocked(ctx)
		if err != nil || !found {
			t.Fatal(found, err)
		}
		if journal.LibraryStage == 3 && journal.LibraryPage == 16 {
			return interrupted
		}
		return nil
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("did not interrupt partial source-page batch: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal("source-page recovery failed", err)
	}
	if err := s.view(ctx, func(reader bolt.Reader) error {
		for _, page := range []int{0, 15, 16} {
			_, found, err := s.readIndexValueReader(reader, inferredSourcePageNS, inferredPageID(id, page), 16<<10)
			if err != nil || found {
				return fmt.Errorf("source page %d remains: found=%t err=%v", page, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		progress, found, err := s.GetEnrichmentProgress(ctx, source)
		if err != nil || !found || !progress.Suppressed || slices.Contains(progress.Entities, id) {
			t.Fatalf("source receipt was not preserved: found=%t err=%v progress=%+v", found, err, progress)
		}
		if _, found, err := s.GetObservation(ctx, source); err != nil || !found {
			t.Fatalf("source lost: found=%t err=%v", found, err)
		}
	}
}

func TestInferredEntryErasureRejectsMalformedJournalOnReopen(t *testing.T) {
	ctx := context.Background()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	for _, journal := range []sourceErasure{
		{SourceID: id[len("auto-"):], Phase: 16, LibraryID: id, LibraryStage: 2, LibraryRow: 1},
		{SourceID: id[len("auto-"):], Phase: 16, LibraryID: id, NoteID: id[len("auto-"):]},
	} {
		path, key := durableTestPath(t), durableTestKey(t, 0x98)
		s, err := OpenDurable(path, key, CreateNew)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Update(ctx, func(tx *Tx) error {
			return tx.putIndexRecord(erasureNamespace, erasureJournalID, mustJSON(journal))
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := OpenDurable(path, key, OpenExisting)
		if reopened != nil {
			_ = reopened.Close()
		}
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("malformed erasure journal was accepted: %+v, err=%v", journal, err)
		}
	}
}

func TestInferredEntryErasureHandlesLegacyDuplicateOverflowSource(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x97), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	var sources []string
	for i := 0; i < 129; i++ {
		text := fmt.Sprintf("Atlas evidence %d.", i)
		chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, chunk.SourceID)
	}
	for _, source := range sources[:2] {
		if err := s.DeleteObservationRecord(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	id, overflow := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example"), sources[128]
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("entry missing: found=%t err=%v", found, err)
		}
		count := record.SourceCount
		if err := tx.appendInferredSource(&record, overflow); err != nil {
			return err
		}
		if record.SourceCount != count || slices.Contains(record.Sources, overflow) {
			return fmt.Errorf("existing overflow source was appended twice")
		}
		// Preserve coverage for legacy stores already written with the duplicate.
		record.Sources = append(record.Sources, overflow)
		sort.Strings(record.Sources)
		record.SourceCount++
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteInferredKnowledge(ctx, id); err != nil {
		t.Fatalf("legacy duplicate blocked deletion: %v", err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, overflow)
	if err != nil || !found || !progress.Suppressed || slices.Contains(progress.Entities, id) {
		t.Fatalf("duplicate receipt not safely removed: found=%t err=%v progress=%+v", found, err, progress)
	}
}

func TestStaleErasureRecoveryCannotDeleteRecreatedEntry(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x96), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	first := enrichmentFixture(t, s, "work.example", "Atlas old evidence.", derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas old evidence."})
	if err := s.ApplyEnrichment(ctx, first); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	if err := s.deleteInferredKnowledgeStaged(ctx, id, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatalf("could not leave pending erasure: %v", err)
	}
	var newer enrich.Chunk
	if err := s.recoverSourceDeletion(ctx, func() {
		if err := s.DeleteInferredKnowledge(ctx, id); err != nil {
			t.Fatal(err)
		}
		newer = enrichmentFixture(t, s, "work.example", "Atlas new evidence.", derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas new evidence."})
		if err := s.ApplyEnrichment(ctx, newer); err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 || entity.Facts[0].Text != "Atlas new evidence." {
		t.Fatalf("stale recovery deleted newly created entry: found=%t entity=%+v err=%v", found, entity, err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, newer.SourceID)
	if err != nil || !found || progress.Suppressed || !slices.Contains(progress.Entities, id) {
		t.Fatalf("stale recovery changed new source: found=%t progress=%+v err=%v", found, progress, err)
	}
}
