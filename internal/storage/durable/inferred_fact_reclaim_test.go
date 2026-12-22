package durable

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestSparseFactPagesRecoverCurrentNoteAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe9)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var doc notes.Document
	var confirmedSource string
	for revision := 1; revision <= 35; revision++ {
		text := fmt.Sprintf("Atlas sparse revision %02d uses Go.", revision)
		if revision == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatal(revision, err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("sparse-fact-pages"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
			t.Fatal(revision, err)
		}
		if revision == 1 {
			confirmedSource = doc.SourceID
			entity, found, err := s.GetInferredKnowledge(ctx, id)
			if err != nil || !found || len(entity.Facts) != 1 {
				t.Fatal(entity, found, err)
			}
			if err := s.ConfirmInferredFact(ctx, id, entity.Facts[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Simulate a pre-existing sparse physical layout without changing any fact.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing subject: %t %v", found, err)
		}
		var facts []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(tx.writer, id, i)
			if err != nil {
				return err
			}
			facts = append(facts, page.Facts...)
		}
		if len(facts) != 35 {
			return fmt.Errorf("fixture facts: %d", len(facts))
		}
		for i, fact := range facts {
			page := inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{fact}}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record.FactPageCount = len(facts)
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	if entity, found, err := s.GetInferredKnowledge(ctx, id); err != nil || found && len(entity.Facts) > 0 {
		t.Fatalf("fixture did not hide current fact: %+v %t %v", entity, found, err)
	}
	_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !changed {
		t.Fatalf("oversized sparse facts were not reclaimed: %t %v", changed, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 100; step++ {
		if _, _, _, err := s.ResumeNoteClaimRetirement(ctx); err != nil {
			t.Fatal(step, err)
		}
		entity, found, err := s.GetInferredKnowledge(ctx, id)
		if err != nil {
			t.Fatal(step, err)
		}
		if found && !entity.FactsHasMore && len(entity.Facts) == 1 && entity.Facts[0].Sources[0].ID == doc.SourceID {
			progress, found, err := s.GetEnrichmentProgress(ctx, confirmedSource)
			if err != nil || !found || !slices.Contains(progress.Entities, id) {
				t.Fatal("confirmed receipt lost", progress, found, err)
			}
			return
		}
	}
	var sizes []int
	var raw inferredRecord
	_ = s.view(ctx, func(r bolt.Reader) error {
		var err error
		raw, _, err = s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		for i := 0; i < raw.FactPageCount; i++ {
			p, e := s.readInferredFactPage(r, id, i)
			if e != nil {
				return e
			}
			sizes = append(sizes, len(p.Facts))
		}
		return nil
	})
	t.Fatalf("current note remains hidden: pages=%d scan=%d factCount=%d sizes=%v", raw.FactPageCount, raw.ReclaimFactPage, raw.FactCount, sizes)
}

func TestSparseFactReclaimKeepsAppendOrderAndFencesCursors(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xea), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	fact := func(i int) knowledge.Fact {
		return knowledge.Fact{ID: fmt.Sprintf("fact-%d", i), Text: fmt.Sprintf("fact %d", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: []string{fmt.Sprintf("%064x", i+1)}}
	}
	want := []knowledge.Fact{fact(0), fact(1)}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i, f := range want {
			page := inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{f}}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: 2, FactPageCount: 2}, false)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || first.Next == "" {
		t.Fatal(first, err)
	}
	step := func() (bool, error) {
		var more bool
		err := s.inferredUpdate(ctx, func(tx *Tx) error {
			record, found, err := s.readInferredRecord(tx.writer, id)
			if err != nil || !found {
				return fmt.Errorf("missing record: %v", err)
			}
			_, _, more, err = tx.reclaimSparseInferredFactPage(record)
			return err
		})
		return more, err
	}
	if _, err := step(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 1}); !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("cursor after movement: %v", err)
	}
	// Fill the former empty tail and extend to a new one between quanta.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		for i := 2; i < 11; i++ {
			f := fact(i)
			want = append(want, f)
			if err := tx.appendInferredFact(&record, f); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		more, err := step()
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		var got []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Facts...)
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("facts changed order or provenance: got=%+v want=%+v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSparseFactReclaimSkipsByteFullDestinationWithoutLosingOrder(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xeb), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	var supersedes []string
	for i := 0; i < 26; i++ {
		supersedes = append(supersedes, fmt.Sprintf("%064x", i+1))
	}
	var sources []knowledge.Source
	for i := 0; i < 64; i++ {
		sources = append(sources, knowledge.Source{ID: fmt.Sprintf("%064x", i+100)})
	}
	var facts []knowledge.Fact
	for i := 0; i < 8; i++ {
		facts = append(facts, knowledge.Fact{ID: fmt.Sprintf("fact-%d", i), Text: strings.Repeat("x", knowledge.MaxTextBytes), State: knowledge.Confirmed, Sources: sources, Supersedes: supersedes})
	}
	split := 1
	for split < len(facts) && len(mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: facts[:split+1]})) <= inferredFactPageBytes {
		split++
	}
	if split == len(facts) {
		t.Fatal("fixture must fill destination by bytes before fact count")
	}
	facts = facts[:split+1]
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < 35; i++ {
			page := inferredFactPage{EntityID: id, Index: i}
			if i == 0 {
				page.Facts = facts[:split]
			}
			if i == 34 {
				page.Facts = facts[split:]
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: len(facts), FactPageCount: 35}, false)
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if err := s.inferredUpdate(ctx, func(tx *Tx) error {
			record, found, err := s.readInferredRecord(tx.writer, id)
			if err != nil || !found {
				return fmt.Errorf("missing record: %v", err)
			}
			_, _, _, err = tx.reclaimSparseInferredFactPage(record)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		var got []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			if len(mustJSON(page)) > inferredFactPageBytes {
				return fmt.Errorf("page %d exceeds byte limit", i)
			}
			got = append(got, page.Facts...)
		}
		if !reflect.DeepEqual(got, facts) {
			return fmt.Errorf("facts changed order or provenance")
		}
		if record.FactPageCount >= 35 {
			return fmt.Errorf("empty gap was not reclaimed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSparseFactReclaimRollsBackOnCorruptSourcePage(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xec), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	page := inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{{ID: "fact-0", Text: "original", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}}}
	original := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: 2, FactPageCount: 2}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(page)); err != nil {
			return err
		}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 1), []byte("invalid json")); err != nil {
			return err
		}
		return tx.putInferredRecord(original, false)
	}); err != nil {
		t.Fatal(err)
	}
	var baseline inferredRecord
	var baselinePage inferredFactPage
	if err := s.view(ctx, func(r bolt.Reader) error {
		var err error
		baseline, _, err = s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		baselinePage, err = s.readInferredFactPage(r, id, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		_, _, _, err = tx.reclaimSparseInferredFactPage(record)
		return err
	})
	if err == nil {
		t.Fatal("corrupt source page accepted")
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		got, err := s.readInferredFactPage(r, id, 0)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, baselinePage) || !reflect.DeepEqual(record, baseline) {
			return fmt.Errorf("failed transaction changed facts or metadata")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSparseFactReclaimRestartsScanAfterLayoutChange(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xed), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	fact := func(i int) knowledge.Fact {
		return knowledge.Fact{ID: fmt.Sprintf("fact-%d", i), Text: fmt.Sprintf("fact %d", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < 10; i++ {
			page := inferredFactPage{EntityID: id, Index: i}
			if i == 0 {
				page.Facts = []knowledge.Fact{fact(0)}
			}
			if i == 9 {
				page.Facts = []knowledge.Fact{fact(2)}
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: 2, FactPageCount: 10}, false)
	}); err != nil {
		t.Fatal(err)
	}
	step := func() error {
		return s.inferredUpdate(ctx, func(tx *Tx) error {
			record, _, err := s.readInferredRecord(tx.writer, id)
			if err != nil {
				return err
			}
			_, _, _, err = tx.reclaimSparseInferredFactPage(record)
			return err
		})
	}
	if err := step(); err != nil {
		t.Fatal(err)
	} // scan past pages 1–8
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		if record.ReclaimFactScan != 9 {
			return fmt.Errorf("unexpected scan position: %d", record.ReclaimFactScan)
		}
		page := inferredFactPage{EntityID: id, Index: 1, Facts: []knowledge.Fact{fact(1)}}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 1), mustJSON(page)); err != nil {
			return err
		}
		record.FactCount++
		if err := rotateInferredFactCursor(&record); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, _, err := s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		var got []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Facts...)
		}
		if !reflect.DeepEqual(got, []knowledge.Fact{fact(0), fact(1), fact(2)}) {
			return fmt.Errorf("layout change reordered facts: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
