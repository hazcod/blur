package durable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

func seedSparseInferredFacts(t *testing.T, s *Store, id string, count, firstPageSize int) {
	t.Helper()
	facts := make([]knowledge.Fact, count)
	for i := range facts {
		facts[i] = knowledge.Fact{ID: fmt.Sprintf("fact-%03d", i), Text: fmt.Sprintf("Atlas fact %03d.", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	}
	if err := s.inferredUpdate(context.Background(), func(tx *Tx) error {
		pageIndex := 0
		for start := 0; start < count; pageIndex++ {
			size := inferredFactPageSize
			if pageIndex == 0 {
				size = firstPageSize
			}
			end := min(start+size, count)
			page := inferredFactPage{EntityID: id, Index: pageIndex, Facts: facts[start:end]}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, pageIndex), mustJSON(page)); err != nil {
				return err
			}
			start = end
		}
		record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: count, FactPageCount: pageIndex}
		return tx.putInferredRecord(record, false)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInferredFactInitialCursorTracksSparsePhysicalPages(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x81), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 140, 6)
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 128 || !entity.FactsHasMore || entity.FactsNext == "" {
		t.Fatalf("initial page: found=%t facts=%d more=%t err=%v", found, len(entity.Facts), entity.FactsHasMore, err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 32})
	if err != nil || len(page.Facts) != 12 || page.Facts[0].ID != "fact-128" || page.Facts[11].ID != "fact-139" || page.HasMore {
		t.Fatalf("continuation repeated or skipped facts: %+v err=%v", page, err)
	}
}

func TestInferredFactInitialCursorTracksFilteredSourcePositions(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x84), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	doc, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	oldSource := doc.SourceID
	if _, err := s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, "Atlas revised evidence.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 140, 8)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("record missing: found=%t err=%v", found, err)
		}
		page, err := s.readInferredFactPage(tx.writer, id, 0)
		if err != nil {
			return err
		}
		page.Facts[0].Sources = []knowledge.Source{{ID: oldSource}}
		page.Facts[0].State = knowledge.Proposed
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(page)); err != nil {
			return err
		}
		overflow, err := s.readInferredFactPage(tx.writer, id, 16)
		if err != nil {
			return err
		}
		overflow.Facts[0].Sources = []knowledge.Source{{ID: oldSource}}
		overflow.Facts[1].Sources = []knowledge.Source{{ID: oldSource}, {UserAuthored: true}}
		overflow.Facts[2].Sources = []knowledge.Source{{ID: strings.Repeat("f", 64)}, {UserAuthored: true}}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 16), mustJSON(overflow)); err != nil {
			return err
		}
		record.Sources, record.SourceCount = []string{oldSource}, 1
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 127 || !entity.FactsHasMore {
		t.Fatalf("filtered initial page: found=%t facts=%d more=%t err=%v", found, len(entity.Facts), entity.FactsHasMore, err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 32})
	if err != nil || len(page.Facts) != 11 || page.Facts[0].ID != "fact-129" || len(page.Facts[0].Sources) != 1 || !page.Facts[0].Sources[0].UserAuthored || len(page.Facts[1].Sources) != 1 || !page.Facts[1].Sources[0].UserAuthored || page.HasMore {
		t.Fatalf("filtered page continuation repeated or skipped facts: %+v err=%v", page, err)
	}
}

func TestInferredFactCursorRejectsCompactionAndRecreatedEntry(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x82)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 4, 4)
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 2})
	if err != nil || len(first.Facts) != 2 || !first.HasMore {
		t.Fatalf("first: %+v %v", first, err)
	}
	if err := s.DismissInferredFact(ctx, id, first.Facts[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 2}); !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("compacted page did not reject stale cursor: %v", err)
	}
	fresh, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 2})
	if err != nil || len(fresh.Facts) != 2 || fresh.Facts[0].ID != "fact-001" || fresh.Facts[1].ID != "fact-002" || !fresh.HasMore {
		t.Fatalf("fresh page: %+v %v", fresh, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	last, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: fresh.Next, Limit: 2})
	if err != nil || len(last.Facts) != 1 || last.Facts[0].ID != "fact-003" {
		t.Fatalf("valid cursor lost after reopen: %+v %v", last, err)
	}
	if err := s.DeleteInferredKnowledge(ctx, id); err != nil {
		t.Fatal(err)
	}
	seedSparseInferredFacts(t, s, id, 4, 4)
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: fresh.Next, Limit: 2}); !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("old cursor continued into recreated entry: %v", err)
	}
}

func TestInferredFactCursorRejectsSourceErasureCompaction(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x83), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var sources []string
	for i := 0; i < 4; i++ {
		text := fmt.Sprintf("Atlas captured fact %d.", i)
		chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, chunk.SourceID)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 2})
	if err != nil || !first.HasMore {
		t.Fatalf("first: %+v %v", first, err)
	}
	if err := s.DeleteObservationRecord(ctx, sources[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 2}); !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("erasure-compacted cursor silently continued: %v", err)
	}
}

func TestLegacyPagedFactCursorSurvivesNoncompactingWrites(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x85), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 4, 4)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing fixture: found=%t err=%v", found, err)
		}
		record.FactCursorEpoch = ""
		return tx.putIndexValueLocked(inferredEntityNS, id, mustJSON(record))
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 2})
	if err != nil || !first.HasMore {
		t.Fatalf("first: %+v %v", first, err)
	}
	if err := s.CorrectInferredFact(ctx, id, first.Facts[0].ID, "Atlas corrected detail."); err != nil {
		t.Fatal(err)
	}
	text := "Atlas recorded another detail."
	chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 8})
	if err != nil || len(page.Facts) != 3 || page.Facts[0].ID != "fact-002" || page.Facts[1].ID != "fact-003" || page.Facts[2].Text != text {
		t.Fatalf("legacy cursor changed after noncompacting writes: %+v %v", page, err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: "facts:0:2", Limit: 8}); !errors.Is(err, enrich.ErrInvalid) {
		t.Fatalf("unfenced pre-upgrade cursor should require refresh: %v", err)
	}
}

func TestLegacyInlineAndOverflowFactsSurviveNewEnrichment(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing_overflow_%t", overflow), func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x86), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
			facts := make([]knowledge.Fact, knowledge.MaxFacts)
			for i := range facts {
				facts[i] = knowledge.Fact{ID: fmt.Sprintf("legacy-%03d", i), Text: fmt.Sprintf("Atlas legacy fact %03d.", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
			}
			record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, Facts: facts}, FactCount: len(facts)}
			var old knowledge.Fact
			if overflow {
				old = knowledge.Fact{ID: "legacy-overflow", Text: "Atlas old overflow fact.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
				record.FactPageCount = 1
				record.FactCount++
			}
			if err := s.inferredUpdate(ctx, func(tx *Tx) error {
				if err := tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1}, false); err != nil {
					return err
				}
				if overflow {
					if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{old}})); err != nil {
						return err
					}
				}
				encoded := mustJSON(record)
				if err := tx.putIndexValueLocked(inferredEntityNS, id, encoded); err != nil {
					return err
				}
				return tx.putInferredOrder(kindInferredEntity, id, len(encoded))
			}); err != nil {
				t.Fatal(err)
			}
			text := "Atlas newly captured fact."
			chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
			if err := s.ApplyEnrichment(ctx, chunk); err != nil {
				t.Fatal(err)
			}
			entity, found, err := s.GetInferredKnowledge(ctx, id)
			if err != nil || !found || len(entity.Facts) != 128 || !entity.FactsHasMore {
				t.Fatalf("legacy entry: found=%t facts=%d more=%t err=%v", found, len(entity.Facts), entity.FactsHasMore, err)
			}
			page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 8})
			want := 1
			if overflow {
				want = 2
			}
			if err != nil || len(page.Facts) != want || page.Facts[want-1].Text != text || overflow && page.Facts[0].ID != old.ID || page.HasMore {
				t.Fatalf("legacy overflow lost: %+v err=%v", page, err)
			}
		})
	}
}

func TestLegacyOverflowRemainsVisibleAfterLastInlineDismissal(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x87), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	inline := knowledge.Fact{ID: "inline", Text: "Atlas inline detail.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	overflow := knowledge.Fact{ID: "overflow", Text: "Atlas overflow detail.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, Facts: []knowledge.Fact{inline}}, FactCount: 2, FactPageCount: 1}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1}, false); err != nil {
			return err
		}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{overflow}})); err != nil {
			return err
		}
		encoded := mustJSON(record)
		if err := tx.putIndexValueLocked(inferredEntityNS, id, encoded); err != nil {
			return err
		}
		return tx.putInferredOrder(kindInferredEntity, id, len(encoded))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DismissInferredFact(ctx, id, inline.ID); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 || entity.Facts[0].ID != overflow.ID {
		t.Fatalf("overflow fact hidden: found=%t entity=%+v err=%v", found, entity, err)
	}
}

func TestLegacyNearCapacityCorrectionPreservesOverflow(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x88), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	facts := make([]knowledge.Fact, 128)
	for i := range facts {
		facts[i] = knowledge.Fact{ID: fmt.Sprintf("legacy-%03d", i), Text: strings.Repeat("x", 600), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	}
	facts[0].Text = "Short."
	overflow := knowledge.Fact{ID: "overflow", Text: "Overflow must survive.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, Facts: facts}, FactCount: 129, FactPageCount: 1}
	// Leave less space than the correction needs, while each individual fact
	// remains valid. The write must free metadata without losing overflow.
	for i := 1; i < len(facts); i++ {
		remaining := enrich.MaxEntityBytes - 128 - len(mustJSON(record))
		if remaining <= 0 {
			break
		}
		facts[i].Text += strings.Repeat("y", min(remaining, knowledge.MaxTextBytes-len(facts[i].Text)))
	}
	size := len(mustJSON(record))
	if size > enrich.MaxEntityBytes || size < enrich.MaxEntityBytes-256 {
		t.Fatalf("fixture not close to capacity: %d", size)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1}, false); err != nil {
			return err
		}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{overflow}})); err != nil {
			return err
		}
		encoded := mustJSON(record)
		if err := tx.putIndexValueLocked(inferredEntityNS, id, encoded); err != nil {
			return err
		}
		return tx.putInferredOrder(kindInferredEntity, id, len(encoded))
	}); err != nil {
		t.Fatal(err)
	}
	correction := strings.Repeat("c", enrich.MaxCorrectionBytes)
	if err := s.CorrectInferredFact(ctx, id, facts[0].ID, correction); err != nil {
		t.Fatalf("valid legacy correction blocked by metadata limit: %v", err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 128 || entity.Facts[0].Text != correction || !entity.FactsHasMore {
		t.Fatalf("corrected entry: found=%t facts=%d more=%t err=%v", found, len(entity.Facts), entity.FactsHasMore, err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 8})
	if err != nil || len(page.Facts) != 1 || page.Facts[0].ID != overflow.ID {
		t.Fatalf("overflow lost during correction: %+v err=%v", page, err)
	}
}

func TestLargeLegacyLayoutRetainsOverflowAndStableAppendCursor(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x89), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	inline := knowledge.Fact{ID: "inline", Text: "Atlas inline detail.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	const pages = maxAtomicLegacyOverflowPages + 1
	record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, Facts: []knowledge.Fact{inline}}, FactCount: pages + 1, FactPageCount: pages}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1}, false); err != nil {
			return err
		}
		for i := 0; i < pages; i++ {
			fact := knowledge.Fact{ID: fmt.Sprintf("old-%02d", i), Text: fmt.Sprintf("Atlas older detail %d.", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{fact}})); err != nil {
				return err
			}
		}
		encoded := mustJSON(record)
		if err := tx.putIndexValueLocked(inferredEntityNS, id, encoded); err != nil {
			return err
		}
		return tx.putInferredOrder(kindInferredEntity, id, len(encoded))
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || !first.HasMore || first.Facts[0].ID != inline.ID {
		t.Fatalf("first: %+v %v", first, err)
	}
	text := "Atlas newly captured detail."
	chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 100})
	if err != nil || len(page.Facts) != pages+1 || page.Facts[0].ID != "old-00" || page.Facts[pages-1].ID != "old-32" || page.Facts[pages].Text != text || page.HasMore {
		t.Fatalf("legacy overflow changed or disappeared: %+v err=%v", page, err)
	}
	if err := s.DismissInferredFact(ctx, id, inline.ID); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != maxFactPageReads || entity.Facts[0].ID != "old-00" || !entity.FactsHasMore {
		t.Fatalf("remaining overflow hidden: found=%t facts=%d err=%v", found, len(entity.Facts), err)
	}
	remaining, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: entity.FactsNext, Limit: 100})
	if err != nil || len(entity.Facts)+len(remaining.Facts) != pages+1 || remaining.Facts[len(remaining.Facts)-1].Text != text || remaining.HasMore {
		t.Fatalf("remaining overflow continuation: %+v err=%v", remaining, err)
	}
}

func TestLegacySparseOverflowInitialReadAndContinuationAreBounded(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x90), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	inline := knowledge.Fact{ID: "inline", Text: "Atlas inline.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	late := knowledge.Fact{ID: "late", Text: "Atlas late.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	const pages = 1100
	for start := 0; start < pages; start += 100 {
		if err := s.inferredUpdate(ctx, func(tx *Tx) error {
			for i := start; i < min(start+100, pages); i++ {
				page := inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{}}
				if i == pages-1 {
					page.Facts = []knowledge.Fact{late}
				}
				if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1}, false); err != nil {
			return err
		}
		record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, Facts: []knowledge.Fact{inline}}, FactCount: 2, FactPageCount: pages}
		encoded := mustJSON(record)
		if err := tx.putIndexValueLocked(inferredEntityNS, id, encoded); err != nil {
			return err
		}
		return tx.putInferredOrder(kindInferredEntity, id, len(encoded))
	}); err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 || entity.Facts[0].ID != inline.ID || !entity.FactsHasMore || entity.FactsNext == "" {
		t.Fatalf("initial sparse window: found=%t facts=%d more=%t err=%v", found, len(entity.Facts), entity.FactsHasMore, err)
	}
	cursor := entity.FactsNext
	var got []knowledge.Fact
	for calls := 0; cursor != "" && calls < pages; calls++ {
		page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: cursor, Limit: 128})
		if err != nil {
			t.Fatalf("continuation %d: %v", calls, err)
		}
		got = append(got, page.Facts...)
		if page.HasMore && (page.Next == "" || page.Next == cursor) {
			t.Fatalf("continuation did not advance: %+v", page)
		}
		cursor = page.Next
	}
	if cursor != "" || len(got) != 1 || got[0].ID != late.ID {
		t.Fatalf("late fact not reached: cursor=%q facts=%+v", cursor, got)
	}
}

func TestInferredFactContinuationBoundsSourceChecksWithoutSkippingFacts(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x91), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 6, 6)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		page, err := s.readInferredFactPage(tx.writer, id, 0)
		if err != nil {
			return err
		}
		var ids []string
		for i := range page.Facts {
			page.Facts[i].Sources = nil
			for j := 0; j < 64; j++ {
				id := fmt.Sprintf("%064x", i*64+j+1)
				ids = append(ids, id)
				page.Facts[i].Sources = append(page.Facts[i].Sources, knowledge.Source{ID: id})
			}
		}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(page)); err != nil {
			return err
		}
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("record missing: found=%t err=%v", found, err)
		}
		record.Sources, record.SourceCount = ids[:knowledge.MaxFacts], len(ids)
		for start := knowledge.MaxFacts; start < len(ids); start += inferredSourcePageSize {
			index := record.SourcePageCount
			sources := inferredSourcePage{EntityID: id, Index: index, Sources: ids[start:min(start+inferredSourcePageSize, len(ids))]}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, index), mustJSON(sources)); err != nil {
				return err
			}
			record.SourcePageCount++
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 6})
	if err != nil || len(first.Facts) != 4 || !first.HasMore || first.Next == "" {
		t.Fatalf("first page: %+v err=%v", first, err)
	}
	last, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 6})
	if err != nil || len(last.Facts) != 2 || last.Facts[0].ID != "fact-004" || last.Facts[1].ID != "fact-005" || last.HasMore {
		t.Fatalf("last page: %+v err=%v", last, err)
	}
}

func TestInferredFactContinuationSourceDirectoryCapacityPreservesPrefix(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x92), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 4, 4)
	inlineID := fmt.Sprintf("%064x", 1)
	overflowID := fmt.Sprintf("%064x", 2)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		facts, err := s.readInferredFactPage(tx.writer, id, 0)
		if err != nil {
			return err
		}
		facts.Facts[1].Sources = []knowledge.Source{{ID: inlineID}}
		facts.Facts[2].Sources = []knowledge.Source{{ID: overflowID}}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(facts)); err != nil {
			return err
		}
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("record missing: found=%t err=%v", found, err)
		}
		record.Sources = []string{inlineID}
		for i := 0; i <= maxFactContinuationSourcePages; i++ {
			source := fmt.Sprintf("%064x", i+2)
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{source}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
			record.SourcePageCount++
		}
		record.SourceCount = 1 + record.SourcePageCount
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 4})
	if err != nil || len(first.Facts) != 2 || first.Facts[0].ID != "fact-000" || first.Facts[1].ID != "fact-001" || !first.HasMore || first.Next == "" {
		t.Fatalf("readable prefix: %+v err=%v", first, err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 4}); !errors.Is(err, enrich.ErrCapacity) {
		t.Fatalf("expected explicit capacity at unresolved source: %v", err)
	}
}

func TestNameLookupsReportIncompleteFactWindows(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x93), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 140, 8)
	entities, limited, err := s.FindInferredKnowledgeByNames(ctx, []string{"Atlas"}, 8)
	if err != nil || len(entities) != 1 || !entities[0].FactsHasMore || !limited {
		t.Fatalf("exact lookup hid incomplete fact coverage: entities=%+v limited=%t err=%v", entities, limited, err)
	}
	parts, limited, err := s.FindInferredKnowledgeByNamePartsInScope(ctx, []string{"Atlas"}, 8, nil, nil, nil, nil)
	if err != nil || len(parts) != 1 || !parts[0].FactsHasMore || !limited {
		t.Fatalf("name-part lookup hid incomplete fact coverage: entities=%+v limited=%t err=%v", parts, limited, err)
	}
}

func TestNameLookupsReportFilteredWindowWithoutExposingObsoleteSubject(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x94), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	doc, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	oldSource := doc.SourceID
	if _, err := s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, "Atlas revised evidence.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 129, 8)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for index := 0; index < 16; index++ {
			page, err := s.readInferredFactPage(tx.writer, id, index)
			if err != nil {
				return err
			}
			for i := range page.Facts {
				page.Facts[i].Sources = []knowledge.Source{{ID: oldSource}}
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, index), mustJSON(page)); err != nil {
				return err
			}
		}
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("record missing: found=%t err=%v", found, err)
		}
		record.Sources, record.SourceCount = []string{oldSource}, 1
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	entities, limited, err := s.FindInferredKnowledgeByNames(ctx, []string{"Atlas"}, 8)
	if err != nil || len(entities) != 0 || !limited {
		t.Fatalf("exact lookup exposed stale subject or claimed complete recall: entities=%+v limited=%t err=%v", entities, limited, err)
	}
	parts, limited, err := s.FindInferredKnowledgeByNamePartsInScope(ctx, []string{"Atlas"}, 8, nil, nil, nil, nil)
	if err != nil || len(parts) != 0 || !limited {
		t.Fatalf("name-part lookup exposed stale subject or claimed complete recall: entities=%+v limited=%t err=%v", parts, limited, err)
	}
}
