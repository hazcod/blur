package durable

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestInferredFactCompactionPreservesFactsAndFencesCursors(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xc6)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 15, 2)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		page, err := s.readInferredFactPage(tx.writer, id, 0)
		if err != nil {
			return err
		}
		page.Facts[0].Supersedes = []string{strings.Repeat("a", 64)}
		return tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(page))
	}); err != nil {
		t.Fatal(err)
	}
	before, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 128})
	if err != nil || len(before.Facts) != 15 {
		t.Fatal(before, err)
	}
	first, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 3})
	if err != nil || !first.HasMore {
		t.Fatal(first, err)
	}
	abort := errors.New("abort compaction")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.compactInferredFactPages(id); err != nil {
			return err
		}
		return abort
	}); err == nil {
		t.Fatal("aborted compaction committed")
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 3}); err != nil {
		t.Fatalf("rollback invalidated original cursor: %v", err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error { return tx.compactInferredFactPages(id) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 3}); !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("old cursor survived reordered pages: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 3})
	if err != nil || !fresh.HasMore {
		t.Fatal(fresh, err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error { return tx.compactInferredFactPages(id) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: fresh.Next, Limit: 3}); err != nil {
		t.Fatalf("no-op compaction invalidated cursor: %v", err)
	}
	after, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 128})
	if err != nil || !reflect.DeepEqual(before.Facts, after.Facts) {
		t.Fatalf("facts changed during compaction: before=%+v after=%+v err=%v", before, after, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.FactPageCount != 2 {
			return fmt.Errorf("incorrect compacted page count: %+v %v", record, err)
		}
		_, found, err = s.readIndexValueReader(r, inferredFactPageNS, inferredPageID(id, 2), inferredFactPageBytes)
		if err != nil || found {
			return fmt.Errorf("trailing page retained: found=%t err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInferredFactCompactionRespectsByteLimitAndPreservesProvenance(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xc7), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	var sources []knowledge.Source
	for i := 1; i <= 64; i++ {
		sources = append(sources, knowledge.Source{ID: fmt.Sprintf("%064x", i)})
	}
	var facts []knowledge.Fact
	for i := 0; i < 12; i++ {
		facts = append(facts, knowledge.Fact{ID: fmt.Sprintf("fact-%d", i), Text: strings.Repeat("x", knowledge.MaxTextBytes), State: knowledge.Confirmed, Sources: sources, Supersedes: []string{fmt.Sprintf("%064x", 1000+i)}})
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i, fact := range facts {
			page := inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{fact}}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: len(facts), FactPageCount: len(facts)}
		return tx.putInferredRecord(record, false)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error { return tx.compactInferredFactPages(id) }); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.FactPageCount != 3 {
			return fmt.Errorf("incorrect page count: %+v %v", record, err)
		}
		var got []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			encoded := mustJSON(page)
			size := len(encoded)
			clear(encoded)
			if size > inferredFactPageBytes || len(page.Facts) > inferredFactPageSize {
				return fmt.Errorf("page exceeded limits: bytes=%d facts=%d", size, len(page.Facts))
			}
			got = append(got, page.Facts...)
		}
		if !reflect.DeepEqual(got, facts) {
			return fmt.Errorf("compaction changed order or provenance")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
