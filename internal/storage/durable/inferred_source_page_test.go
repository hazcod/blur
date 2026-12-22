package durable

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestInferredSourcePageReadsPreviouslyWrittenUnsortedIDs(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xac), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	a, b := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2)
	if err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 0), mustJSON(inferredSourcePage{EntityID: id, Index: 0, Sources: []string{b, a}}))
	}); err != nil {
		t.Fatal(err)
	}
	err = s.view(ctx, func(reader bolt.Reader) error {
		page, err := s.readInferredSourcePage(reader, id, 0)
		if err != nil {
			return err
		}
		if len(page.Sources) != 2 || page.Sources[0] != a || page.Sources[1] != b {
			return fmt.Errorf("sources: %v", page.Sources)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("valid legacy source page unreadable: %v", err)
	}
	for _, sources := range [][]string{{a, a}, {a, "invalid"}} {
		if err := s.Update(ctx, func(tx *Tx) error {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			return tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 0), mustJSON(inferredSourcePage{EntityID: id, Index: 0, Sources: sources}))
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.view(ctx, func(reader bolt.Reader) error {
			_, err := s.readInferredSourcePage(reader, id, 0)
			return err
		}); err == nil {
			t.Fatalf("invalid source IDs were accepted: %v", sources)
		}
	}
}

func TestInferredSourceOverflowSurvivesNoteRevisionsAndReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xab)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var doc notes.Document
	for i := 1; i <= 145; i++ {
		text := fmt.Sprintf("Atlas revision %d has a distinct owner.", i)
		if i == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(i)*time.Minute))
		}
		if err != nil {
			t.Fatalf("revision %d: %v", i, err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("source-page-revisions"), End: len(text), Next: len(text), Complete: true,
			Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		// Construct an older unretired history deliberately: normal enrichment
		// now retires obsolete revisions before overflow is needed.
		if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
			t.Fatalf("revision %d inference: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.view(ctx, func(reader bolt.Reader) error {
		encoded, found, err := s.readIndexValueReader(reader, inferredSourcePageNS, inferredPageID(id, 0), 16<<10)
		if err != nil || !found {
			return fmt.Errorf("read persisted page: found=%t err=%v", found, err)
		}
		var stored inferredSourcePage
		if err := json.Unmarshal(encoded, &stored); err != nil {
			return err
		}
		if !slices.IsSorted(stored.Sources) || !slices.Contains(stored.Sources, doc.SourceID) {
			return fmt.Errorf("persisted overflow sources are unsorted or missing the latest revision")
		}
		page, err := s.readInferredSourcePage(reader, id, 0)
		if err != nil {
			return err
		}
		if len(page.Sources) != 17 {
			return fmt.Errorf("expected 17 overflow sources, got %d", len(page.Sources))
		}
		return nil
	}); err != nil {
		t.Fatalf("reopened overflow page: %v", err)
	}
}

func TestInferredSourceOverflowKeepsDistinctCurrentNotes(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xcb)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var newest notes.Document
	for i := 1; i <= knowledge.MaxFacts+1; i++ {
		text := fmt.Sprintf("Atlas current note %03d has a distinct owner.", i)
		newest, err = s.CreateNoteDocument(ctx, text, at.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatalf("note %d: %v", i, err)
		}
		chunk := enrich.Chunk{SourceID: newest.SourceID, ModelKey: enrich.ModelKey("current-source-overflow"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: newest.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatalf("note %d inference: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourceCount != knowledge.MaxFacts+1 || record.SourcePageCount != 1 {
			return fmt.Errorf("missing current source overflow: %+v found=%t err=%v", record, found, err)
		}
		page, err := s.readInferredSourcePage(r, id, 0)
		if err != nil || len(page.Sources) != 1 || page.Sources[0] != newest.SourceID {
			return fmt.Errorf("newest current source lost: %+v err=%v", page, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != knowledge.MaxFacts || !entity.FactsHasMore || !entity.ActivityHasMore {
		t.Fatalf("current facts silently retired: found=%t count=%d more=%t activityMore=%t err=%v", found, len(entity.Facts), entity.FactsHasMore, entity.ActivityHasMore, err)
	}
	last, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 8})
	if err != nil || len(last.Facts) != 1 || len(last.Facts[0].Sources) != 1 || last.Facts[0].Sources[0].ID != newest.SourceID {
		t.Fatalf("current overflow fact lost: %+v err=%v", last, err)
	}
	more, changed, incomplete, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || more || changed || !incomplete {
		t.Fatalf("first bounded sweep: %t %t %t %v", more, changed, incomplete, err)
	}
	more, changed, incomplete, err = s.ResumeNoteClaimRetirement(ctx)
	if err != nil || more || changed || incomplete {
		t.Fatalf("completed current-source sweep repeated: %t %t %t %v", more, changed, incomplete, err)
	}
}
