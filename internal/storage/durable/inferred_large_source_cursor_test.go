package durable

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

func seedLargeSourceFactCursor(t *testing.T, s *Store) (string, knowledge.Fact) {
	t.Helper()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	early, late, missing := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2), fmt.Sprintf("%064x", 3)
	original := knowledge.Fact{ID: "fact", Text: "Supported claim", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: early}, {ID: late}, {ID: missing}, {UserAuthored: true}}}
	if err := s.inferredUpdate(context.Background(), func(tx *Tx) error {
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{original}})); err != nil {
			return err
		}
		for i := 0; i < 130; i++ {
			source := fmt.Sprintf("%064x", i+1000)
			if i == 0 {
				source = early
			}
			if i == 129 {
				source = late
			}
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{source}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactPageCount: 1, FactCount: 1, SourcePageCount: 130, SourceCount: 130}, false)
	}); err != nil {
		t.Fatal(err)
	}
	return id, original
}

func TestFactContinuationScansLargeSourceDirectoryAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xf8)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id, original := seedLargeSourceFactCursor(t, s)
	early, late := original.Sources[0].ID, original.Sources[1].ID
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || len(first.Facts) != 0 || !first.HasMore || first.Next == "" {
		t.Fatalf("expected bounded scan continuation: %+v %v", first, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	last, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 1})
	want := original
	want.Sources = []knowledge.Source{{ID: early}, {ID: late}, {UserAuthored: true}}
	if err != nil || len(last.Facts) != 1 || !reflect.DeepEqual(last.Facts[0], want) || last.HasMore {
		t.Fatalf("current linked support not recovered: %+v %v", last, err)
	}
}

func TestLargeSourceFactCursorRejectsTamperingAndRechecksMutations(t *testing.T) {
	for _, mode := range []string{"tamper", "append", "move", "remove-prune", "remove-retire", "correction", "stale"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf9), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			id, original := seedLargeSourceFactCursor(t, s)
			first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
			if err != nil || first.Next == "" || len(first.Facts) != 0 {
				t.Fatal(first, err)
			}
			if mode == "tamper" {
				raw := []byte(first.Next)
				if raw[8] == 'A' {
					raw[8] = 'B'
				} else {
					raw[8] = 'A'
				}
				_, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: string(raw), Limit: 1})
				if !errors.Is(err, enrich.ErrInvalid) {
					t.Fatalf("tampered cursor accepted: %v", err)
				}
				return
			}
			if err := s.inferredUpdate(ctx, func(tx *Tx) error {
				record, _, err := s.readInferredRecord(tx.writer, id)
				if err != nil {
					return err
				}
				switch mode {
				case "append":
					if err := tx.appendInferredSource(&record, original.Sources[2].ID); err != nil {
						return err
					}
					return tx.putInferredRecord(record, true)
				case "move":
					changed, _, _, err := tx.reclaimSparseInferredSourcePage(record)
					if err != nil {
						return err
					}
					if !changed {
						return fmt.Errorf("fixture failed to move a source")
					}
					return nil
				case "remove-prune":
					progress := enrich.Progress{SourceID: fmt.Sprintf("%064x", 1005), ModelKey: enrich.ModelKey("cursor-removal"), Entities: []string{id}}
					_, err := tx.pruneInferredClaims(progress, false)
					return err
				case "remove-retire":
					progress := enrich.Progress{SourceID: fmt.Sprintf("%064x", 1005), ModelKey: enrich.ModelKey("cursor-removal"), Entities: []string{id}}
					factPage, err := s.readInferredFactPage(tx.writer, id, 0)
					if err != nil {
						return err
					}
					var sourcePages []inferredSourcePage
					for i := 0; i < record.SourcePageCount; i++ {
						page, err := s.readInferredSourcePage(tx.writer, id, i)
						if err != nil {
							return err
						}
						sourcePages = append(sourcePages, page)
					}
					return tx.retireNoteSourceBatch(record, []inferredFactPage{factPage}, sourcePages, []enrich.Progress{progress}, nil)
				case "correction":
					page, err := s.readInferredFactPage(tx.writer, id, 0)
					if err != nil {
						return err
					}
					page.Facts[0].Sources = []knowledge.Source{original.Sources[0], {UserAuthored: true}}
					return tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(page))
				case "stale":
					if err := rotateInferredFactCursor(&record); err != nil {
						return err
					}
					return tx.putInferredRecord(record, true)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 1})
			if mode == "stale" {
				if !errors.Is(err, enrich.ErrStale) {
					t.Fatalf("stale cursor accepted: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "correction" {
				if len(page.Facts) != 1 || len(page.Facts[0].Sources) != 2 || page.Facts[0].Sources[0].ID != original.Sources[0].ID {
					t.Fatal("correction did not restart membership scan", page)
				}
				return
			}
			if len(page.Facts) != 0 || !page.HasMore || page.Next == "" {
				t.Fatal("source-layout change did not restart scan", page)
			}
			page, err = s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: page.Next, Limit: 1})
			if err != nil || len(page.Facts) != 1 {
				t.Fatal(page, err)
			}
			want := []knowledge.Source{original.Sources[0], original.Sources[1]}
			if mode == "append" {
				want = append(want, original.Sources[2])
			}
			want = append(want, knowledge.Source{UserAuthored: true})
			if !reflect.DeepEqual(page.Facts[0].Sources, want) {
				t.Fatalf("wrong support after %s: %+v", mode, page.Facts[0].Sources)
			}
		})
	}
}

func TestLargeSourceFactCursorHandlesSixtyFourHints(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xfa), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	fact := knowledge.Fact{ID: "many-sources", Text: "A richly supported fact", State: knowledge.Confirmed}
	for i := 0; i < 63; i++ {
		fact.Sources = append(fact.Sources, knowledge.Source{ID: fmt.Sprintf("%064x", i+1)})
	}
	fact.Sources = append(fact.Sources, knowledge.Source{ID: fmt.Sprintf("%064x", 130)})
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{fact}})); err != nil {
			return err
		}
		for i := 0; i < 130; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{fmt.Sprintf("%064x", i+1)}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactPageCount: 1, FactCount: 1, SourcePageCount: 130, SourceCount: 130}, false)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || len(first.Facts) != 0 || !first.HasMore || len(first.Next) <= 256 {
		t.Fatal("missing extended continuation", first, err)
	}
	next, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 1})
	if err != nil || len(next.Facts) != 1 || !reflect.DeepEqual(next.Facts[0], fact) || next.HasMore {
		t.Fatal("many-source fact lost support", next, err)
	}
}

func TestFullLargeSourceDirectoryRemainsDiscoverable(t *testing.T) {
	for _, pageCount := range []int{16, 128, 130} {
		t.Run(fmt.Sprint(pageCount), func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xfb), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
			fact := knowledge.Fact{ID: "late-source", Text: "A current supported fact", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: fmt.Sprintf("%064x", pageCount*inferredSourcePageSize)}}}
			if err := s.inferredUpdate(ctx, func(tx *Tx) error {
				if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{fact}})); err != nil {
					return err
				}
				for i := 0; i < pageCount; i++ {
					page := inferredSourcePage{EntityID: id, Index: i}
					for j := 0; j < inferredSourcePageSize; j++ {
						page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
					}
					if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
						return err
					}
				}
				return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactPageCount: 1, FactCount: 1, SourcePageCount: pageCount, SourceCount: pageCount * inferredSourcePageSize}, false)
			}); err != nil {
				t.Fatal(err)
			}
			entity, found, err := s.GetInferredKnowledge(ctx, id)
			if err != nil || !found || !entity.FactsHasMore || entity.FactsNext == "" {
				t.Fatalf("large subject not inspectable: %+v %t %v", entity, found, err)
			}
			page, err := s.ListInferredKnowledge(ctx, enrich.PageRequest{Limit: 10})
			if err != nil || len(page.Entities) != 1 || page.Entities[0].ID != id || !page.Entities[0].FactsHasMore {
				t.Fatalf("large subject not listed: %+v %v", page, err)
			}
			cursor := entity.FactsNext
			for step := 0; step < 5; step++ {
				next, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: cursor, Limit: 1})
				if err != nil {
					t.Fatal(err)
				}
				if len(next.Facts) == 1 {
					if !reflect.DeepEqual(next.Facts[0], fact) {
						t.Fatalf("incorrect fact: %+v", next.Facts)
					}
					return
				}
				if !next.HasMore || next.Next == "" {
					t.Fatalf("no path to current fact: %+v", next)
				}
				cursor = next.Next
			}
			t.Fatal("did not reach current fact")
		})
	}
}

func TestFilteredInitialFactWindowKeepsContinuation(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xfc), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	doc, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	oldSource := doc.SourceID
	if _, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, "Atlas revised evidence.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 144, 8)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for index := 0; index < 17; index++ {
			page, err := s.readInferredFactPage(tx.writer, id, index)
			if err != nil {
				return err
			}
			for i := range page.Facts {
				page.Facts[i].Sources = []knowledge.Source{{ID: oldSource}}
			}
			if err = tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, index), mustJSON(page)); err != nil {
				return err
			}
		}
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("record missing: %t %v", found, err)
		}
		record.Sources, record.SourceCount = []string{oldSource}, 1
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 0 || !entity.FactsHasMore || entity.FactsNext == "" {
		t.Fatalf("subject lost after filtering: %+v %t %v", entity, found, err)
	}
	listing, err := s.ListInferredKnowledge(ctx, enrich.PageRequest{Limit: 10})
	if err != nil || len(listing.Entities) != 1 || !listing.Entities[0].FactsHasMore {
		t.Fatalf("subject missing from listing: %+v %v", listing, err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 16})
	if err != nil || len(page.Facts) != 8 || page.Facts[0].ID != "fact-136" {
		t.Fatalf("later facts lost: %+v %v", page, err)
	}
}
