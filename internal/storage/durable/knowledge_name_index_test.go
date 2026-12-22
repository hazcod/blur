package durable

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestInferredNameLookupFoldsBothSidesWithoutMergingContexts(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x71)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct{ domain, name string }{{"one.example", "José Müller"}, {"two.example", "José Müller"}, {"three.example", "Jose Muller"}} {
		text := fixture.name + " owns the vendor contract renewal."
		chunk := enrichmentFixture(t, s, fixture.domain, text, derive.Proposal{Kind: knowledge.Person, Name: fixture.name, Fact: text})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	if pending, err := s.LibraryNameIndexPending(ctx); err != nil || pending {
		t.Fatal("current writes scheduled needless name migration", pending, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, query := range []string{"jose muller", "JOSÉ MÜLLER", "José Müller", "  jose   muller "} {
		got, err := s.FindInferredKnowledge(ctx, query)
		if err != nil || len(got) != 3 {
			t.Fatalf("%q: got %d contexts, err=%v", query, len(got), err)
		}
		var domains []string
		for _, entity := range got {
			domains = append(domains, entity.Inference.Domain)
		}
		slices.Sort(domains)
		if !slices.Equal(domains, []string{"one.example", "three.example", "two.example"}) {
			t.Fatalf("contexts collapsed: %v", domains)
		}
	}
	rows, more, err := s.FindInferredKnowledgeByNames(ctx, []string{"jose muller", "José Müller"}, 2)
	if err != nil || len(rows) != 2 || !more {
		t.Fatalf("bounded lookup: rows=%d more=%v err=%v", len(rows), more, err)
	}
	for _, row := range rows {
		if err := s.DeleteInferredKnowledge(ctx, row.ID); err != nil {
			t.Fatal(err)
		}
	}
	remaining, err := s.FindInferredKnowledge(ctx, "jose muller")
	if err != nil || len(remaining) != 1 {
		t.Fatalf("deletion retained folded names: %d %v", len(remaining), err)
	}
	if err := s.DeleteObservationRecord(ctx, remaining[0].Facts[0].Sources[0].ID); err != nil {
		t.Fatal(err)
	}
	remaining, err = s.FindInferredKnowledge(ctx, "jose muller")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("erased source retained folded match: %v %v", remaining, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"José Müller", "jose muller", "José Müller", "vendor contract"} {
		if bytesContains(data, []byte(plain)) {
			t.Fatalf("plaintext in store: %q", plain)
		}
	}
}

func TestLegacyInferredNamesBackfillResumesWithoutResurrectingDeletion(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x72)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	var entities []knowledge.Entity
	for _, name := range []string{"José", "Chloé", "Müller"} {
		text := name + " owns the supplier renewal."
		chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Person, Name: name, Fact: text})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
		found, err := s.FindInferredKnowledge(ctx, name)
		if err != nil || len(found) != 1 {
			t.Fatal(found, err)
		}
		entities = append(entities, found[0])
	}
	// Restore precisely the prior layout: primary entities, exact names and
	// source receipts remain, but neither folded postings nor a cursor exist.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for _, entity := range entities {
			if err := tx.deleteNamePostings(entity); err != nil {
				return err
			}
		}
		if err := tx.deleteInferredIndex(inferredMetaNS, foldedRetiredID); err != nil {
			return err
		}
		return tx.deleteInferredIndex(inferredMetaNS, nameTokenCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	after, err := os.ReadFile(path)
	if err != nil || !slices.Equal(before, after) {
		t.Fatal("opening legacy names rewrote the store", err)
	}
	if pending, err := s.LibraryNameIndexPending(ctx); err != nil || !pending {
		t.Fatal("missing pending backfill", pending, err)
	}
	if old, err := s.FindInferredKnowledge(ctx, "José"); err != nil || len(old) != 1 {
		t.Fatal("legacy exact lookup lost", old, err)
	}
	if more, err := s.IndexPendingLibraryNames(ctx, 1); err != nil || !more {
		t.Fatal("backfill was not bounded to one entity", more, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := s.LibraryNameIndexPending(ctx); err != nil || !pending {
		t.Fatal("restart lost pending work", pending, err)
	}
	if err := s.DeleteInferredKnowledge(ctx, entities[1].ID); err != nil {
		t.Fatal(err)
	}
	if more, err := s.IndexPendingLibraryNames(ctx, 32); err != nil || more {
		t.Fatal("backfill failed to drain", more, err)
	}
	for _, fixture := range []struct {
		name  string
		count int
	}{{"jose", 1}, {"chloe", 0}, {"muller", 1}} {
		rows, err := s.FindInferredKnowledge(ctx, fixture.name)
		if err != nil || len(rows) != fixture.count {
			t.Fatalf("after restart %q: %d %v", fixture.name, len(rows), err)
		}
	}
	if err := s.DeleteAllKnowledge(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.FindInferredKnowledge(ctx, "jose"); err != nil || len(rows) != 0 {
		t.Fatal("delete-all retained folded index", rows, err)
	}
	for _, batches := range []int{0, 33} {
		if _, err := s.IndexPendingLibraryNames(ctx, batches); err != enrich.ErrInvalid {
			t.Fatalf("batch bound accepted %d: %v", batches, err)
		}
	}
}

func TestInferredNameLookupReservesPostingReadBudget(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x76), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for i := 0; i < enrich.MaxNameEntries; i++ {
		domain := fmt.Sprintf("workspace-%03d.example", i)
		for source := 0; source < 6; source++ {
			text := fmt.Sprintf("José owns contract %d in workspace %d.", source, i)
			chunk := enrichmentFixture(t, s, domain, text, derive.Proposal{Kind: knowledge.Person, Name: "José", Fact: text})
			if err := s.ApplyEnrichment(ctx, chunk); err != nil {
				t.Fatal(i, source, err)
			}
		}
	}
	legacyCount := 0
	// The legacy algorithm also had the posting scan reserved on top of the default.
	if err := s.viewWithReadLimit(ctx, bolt.MaxTransactionOps+enrich.MaxNameEntries, func(reader bolt.Reader) error {
		ids, err := s.inferredNameIDs(reader, "José")
		if err != nil {
			return err
		}
		for _, id := range ids {
			record, found, err := s.readInferredRecord(reader, id)
			if err != nil {
				return err
			}
			if !found {
				return ErrCorrupt
			}
			if err := s.loadInferredFactWindow(reader, &record); err != nil {
				return err
			}
			if err := s.currentInferredRecord(reader, &record); err != nil {
				return err
			}
			if len(record.Entity.Facts) > 0 {
				legacyCount++
			}
		}
		return nil
	}); err != nil {
		t.Fatal("legacy algorithm unexpectedly failed", err)
	}
	if legacyCount != enrich.MaxNameEntries {
		t.Fatal("legacy count", legacyCount)
	}
	t.Logf("Legacy exact-name algorithm returned all %d contexts within default read budget", legacyCount)
	rows, err := s.FindInferredKnowledge(ctx, "José")
	if err != nil || len(rows) != enrich.MaxNameEntries {
		t.Fatalf("folded lookup regressed a valid exact-name read: rows=%d err=%v", len(rows), err)
	}
}

func TestDetailedNameLookupReportsOmittedCandidatesSeparately(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xed), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	for _, domain := range []string{"alpha.example", "beta.example"} {
		chunk := enrichmentFixture(t, s, domain, "Atlas uses Go.", derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas uses Go."})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	got, candidates, facts, err := s.FindInferredKnowledgeByNamesDetailedInScope(ctx, []string{"Atlas"}, 1, nil, nil)
	if err != nil || !candidates || facts || len(got) != 1 {
		t.Fatalf("exact candidate truncation was hidden: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
	for _, name := range []string{"Beacon Alpha", "Beacon Beta"} {
		text := name + " uses Go."
		chunk := enrichmentFixture(t, s, "work.example", text, derive.Proposal{Kind: knowledge.Project, Name: name, Fact: text})
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	got, candidates, facts, err = s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"Beacon"}, 1, nil, nil, []knowledge.Kind{knowledge.Project}, nil)
	if err != nil || !candidates || facts || len(got) != 1 {
		t.Fatalf("part candidate truncation was hidden: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
	putNamedEntity(t, s, "work.example", "A Smith")
	got, candidates, facts, err = s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"A"}, 4, nil, nil, nil, nil)
	if err != nil || candidates || facts || len(got) != 1 || got[0].Name != "A Smith" {
		t.Fatalf("bounded short-name discovery missed its exact token: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		return tx.putIndexValueLocked(inferredMetaNS, nameTokenCursorID, mustJSON(libraryNameCursor{}))
	}); err != nil {
		t.Fatal(err)
	}
	_, candidates, _, err = s.FindInferredKnowledgeByNamesDetailedInScope(ctx, []string{"Atlas"}, 4, nil, nil)
	if err != nil || !candidates {
		t.Fatalf("pending name index claimed complete exact discovery: candidates=%t err=%v", candidates, err)
	}
	_, candidates, _, err = s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"Beacon"}, 4, nil, nil, nil, nil)
	if err != nil || !candidates {
		t.Fatalf("pending name index claimed complete part discovery: candidates=%t err=%v", candidates, err)
	}
}

func TestDetailedNameDiscoveryTreatsEmptyLibraryAsComplete(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xef), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if got, candidates, facts, err := s.FindInferredKnowledgeByNamesDetailedInScope(ctx, []string{"Jose"}, 4, nil, nil); err != nil || candidates || facts || len(got) != 0 {
		t.Fatalf("empty exact lookup reported missing subjects: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
	if got, candidates, facts, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"Jose"}, 4, nil, nil, nil, nil); err != nil || candidates || facts || len(got) != 0 {
		t.Fatalf("empty partial lookup reported missing subjects: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
}

func TestUnindexedNameScanDisclosesTruncatedDirectory(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf0), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	// Use real authenticated subject headers, in bounded transactions, to
	// exceed one unindexed-name scan without relying on timing or mocks.
	const total = 513
	for start := 0; start < total; start += 32 {
		end := min(start+32, total)
		if err := s.inferredUpdate(ctx, func(tx *Tx) error {
			for i := start; i < end; i++ {
				name := fmt.Sprintf("Project %04d", i)
				id := enrich.EntityID(knowledge.Project, name, "editor.app", "work.example")
				fact := knowledge.Fact{ID: "fact", Text: name + " is active.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
				record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: name, State: knowledge.Proposed, Facts: []knowledge.Fact{fact}}}
				if err := tx.putInferredRecord(record, false); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate an existing Library whose new name-parts index has not yet
	// completed. The bounded fallback must not claim the scan is complete.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		return tx.deleteInferredIndex(inferredMetaNS, namePartsCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	got, candidates, _, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"Q"}, 4, nil, nil, nil, nil)
	if err != nil || !candidates || len(got) != 0 {
		t.Fatalf("truncated scan claimed a complete negative: %+v candidates=%t err=%v", got, candidates, err)
	}
}

func TestShortNameLookupBeyondDirectoryScanLimit(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf1), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	const total = 514
	for start := 0; start < total; start += 32 {
		end := min(start+32, total)
		if err := s.inferredUpdate(ctx, func(tx *Tx) error {
			for i := start; i < end; i++ {
				name := fmt.Sprintf("Project %04d", i)
				if i == total-1 {
					name = "Q Smith"
				}
				id := enrich.EntityID(knowledge.Project, name, "editor.app", "work.example")
				fact := knowledge.Fact{ID: "fact", Text: name + " is active.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
				record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: name, State: knowledge.Proposed, Facts: []knowledge.Fact{fact}}}
				if err := tx.putInferredRecord(record, false); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, more, facts, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"Q"}, 4, nil, nil, nil, nil)
	if err != nil || more || facts || len(got) != 1 || got[0].Name != "Q Smith" {
		t.Fatalf("short name in large Library: rows=%+v candidates=%t facts=%t err=%v", got, more, facts, err)
	}
}

func TestNamePartsBackfillResumesAndTracksLongNames(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xf2)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	longName := "alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november oscar papa quebec"
	putNamedEntity(t, s, "work.example", "Q Smith")
	putNamedEntity(t, s, "work.example", "S Drop")
	putNamedEntity(t, s, "work.example", longName)
	short, err := s.FindInferredKnowledge(ctx, "Q Smith")
	if err != nil || len(short) != 1 {
		t.Fatal(short, err)
	}
	removed, err := s.FindInferredKnowledge(ctx, "S Drop")
	if err != nil || len(removed) != 1 {
		t.Fatal(removed, err)
	}
	long, err := s.FindInferredKnowledge(ctx, longName)
	if err != nil || len(long) != 1 {
		t.Fatal(long, err)
	}
	// Restore the v2 layout: it omitted short words and all long-name postings.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.deletePosting(wordPostings, "q", short[0].ID); err != nil {
			return err
		}
		if err := tx.deletePosting(wordPostings, "s", removed[0].ID); err != nil {
			return err
		}
		if err := tx.deletePosting(longNamePostings, "all", long[0].ID); err != nil {
			return err
		}
		return tx.deleteInferredIndex(inferredMetaNS, namePartsCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.LibraryNameIndexPending(ctx); err != nil || !pending {
		t.Fatal("upgrade not pending", pending, err)
	}
	if more, err := s.IndexPendingLibraryNames(ctx, 1); err != nil || !more {
		t.Fatal("first backfill batch", more, err)
	}
	if err := s.DeleteInferredKnowledge(ctx, removed[0].ID); err != nil {
		t.Fatal(err)
	}
	putNamedEntity(t, s, "work.example", "R Jones")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = OpenDurable(path, key, OpenExisting); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 10; round++ {
		more, err := s.IndexPendingLibraryNames(ctx, 32)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if pending, err := s.LibraryNameIndexPending(ctx); err != nil || pending {
		t.Fatal("backfill not complete", pending, err)
	}
	for query, want := range map[string]string{
		"Q": "Q Smith", "R": "R Jones",
		"alpha bravo charlie delta echo foxtrot golf hotel india": longName,
	} {
		got, candidates, facts, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{query}, 4, nil, nil, nil, nil)
		if err != nil || candidates || facts || len(got) != 1 || got[0].Name != want {
			t.Fatalf("query %q after restart: %+v candidates=%t facts=%t err=%v", query, got, candidates, facts, err)
		}
	}
	deleted, candidates, _, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"S"}, 4, nil, nil, nil, nil)
	if err != nil || candidates || len(deleted) != 0 {
		t.Fatalf("backfill resurrected deleted short name: %+v candidates=%t err=%v", deleted, candidates, err)
	}
	if err := s.DeleteInferredKnowledge(ctx, long[0].ID); err != nil {
		t.Fatal(err)
	}
	if n := countPostings(t, s, kindLongName); n != 0 {
		t.Fatalf("long-name posting survived deletion: %d", n)
	}
	got, candidates, _, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"alpha bravo charlie delta echo foxtrot golf hotel india"}, 4, nil, nil, nil, nil)
	if err != nil || candidates || len(got) != 0 {
		t.Fatalf("deleted long name found: %+v candidates=%t err=%v", got, candidates, err)
	}
}

func TestLongNameOverflowDisclosesIncompleteCandidates(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf3), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	for start := 0; start < enrich.MaxNameEntries+1; start += 16 {
		end := min(start+16, enrich.MaxNameEntries+1)
		if err := s.inferredUpdate(ctx, func(tx *Tx) error {
			for i := start; i < end; i++ {
				name := fmt.Sprintf("alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november oscar papa item%03d", i)
				id := enrich.EntityID(knowledge.Project, name, "editor.app", "work.example")
				fact := knowledge.Fact{ID: "fact", Text: "Active.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
				if err := tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: name, State: knowledge.Proposed, Facts: []knowledge.Fact{fact}}}, false); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, candidates, _, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"unrelated"}, 4, nil, nil, nil, nil)
	if err != nil || !candidates || len(got) != 0 {
		t.Fatalf("long-name bound hidden: %+v candidates=%t err=%v", got, candidates, err)
	}
}
