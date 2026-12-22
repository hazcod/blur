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
	"github.com/hazcod/blur/internal/tasks"
)

func TestNoteRevisionInferenceRetiresObsoleteClaimsBeforeCapacityBlocksLaterSources(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xb6)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var doc notes.Document
	var firstChunk enrich.Chunk
	var sources []string
	var confirmed knowledge.Fact
	item := taskFixture(99)
	item.UserAuthored = false
	item.Reminder = &tasks.Reminder{DueAt: at.Add(24 * time.Hour), Timezone: "UTC"}
	item.Delivery = tasks.Delivery{State: tasks.Scheduled, At: at, Attempted: true}
	names := []string{"Atlas", "Beacon", "Orion"}
	for revision := 1; revision <= knowledge.MaxFacts+1; revision++ {
		var lines []string
		for _, name := range names {
			lines = append(lines, fmt.Sprintf("%s revision %d uses Go.", name, revision))
		}
		text := strings.Join(lines, " ")
		if revision == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatalf("revision %d edit: %v", revision, err)
		}
		sources = append(sources, doc.SourceID)
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("fixture"), End: len(text), Next: len(text), Complete: true}
		for i, name := range names {
			chunk.Proposals = append(chunk.Proposals, derive.Proposal{Kind: knowledge.Project, Name: name, Fact: lines[i], SourceID: doc.SourceID})
		}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatalf("revision %d inference: %v", revision, err)
		}
		if revision == 1 {
			firstChunk = chunk
			id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
			entity, _, err := s.GetInferredKnowledge(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			confirmed = entity.Facts[0]
			if err := s.ConfirmInferredFact(ctx, id, confirmed); err != nil {
				t.Fatal(err)
			}
			item.SourceID = doc.SourceID
			if err := s.PutTask(ctx, item, 0); err != nil {
				t.Fatal(err)
			}
			item, _, err = s.GetTask(ctx, item.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	// Three subjects at the real limit require bounded independent repair,
	// without starving a different source behind this revision's chunk.
	unrelated := enrichmentFixture(t, s, "work.example", "Vega ships Thursday.", derive.Proposal{Kind: knowledge.Project, Name: "Vega", Fact: "Vega ships Thursday."})
	if err := s.ApplyEnrichment(ctx, unrelated); err != nil {
		t.Fatal("later source blocked", err)
	}
	if progress, found, err := s.GetEnrichmentProgress(ctx, unrelated.SourceID); err != nil || !found || !progress.Complete {
		t.Fatal("later source did not advance", progress, found, err)
	}
	if err := s.ApplyEnrichment(ctx, firstChunk); !errors.Is(err, enrich.ErrSourceGone) {
		t.Fatal("late obsolete inference accepted", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		id := enrich.EntityID(knowledge.Project, name, "sh.blur.notes", "local")
		entity, found, err := s.GetInferredKnowledge(ctx, id)
		if err != nil || !found || len(entity.Facts) != 1 || entity.Facts[0].Sources[0].ID != doc.SourceID {
			t.Fatal("current subject lost", name, entity, found, err)
		}
		var raw inferredRecord
		if err := s.view(ctx, func(r bolt.Reader) error { var err error; raw, _, err = s.readInferredRecord(r, id); return err }); err != nil {
			t.Fatal(err)
		}
		retired := 0
		for _, sourceID := range sources[:len(sources)-1] {
			if slices.Contains(raw.Sources, sourceID) {
				continue
			}
			retired++
			progress, found, err := s.GetEnrichmentProgress(ctx, sourceID)
			if err != nil || !found || !progress.Complete || slices.Contains(progress.Entities, id) {
				t.Fatal("retired claim left a broken reverse receipt", progress, found, err)
			}
		}
		if retired == 0 {
			t.Fatal("obsolete claims still consume the capacity", name)
		}
		if name == "Atlas" {
			facts := slices.Clone(raw.Entity.Facts)
			if err := s.view(ctx, func(r bolt.Reader) error {
				for i := 0; i < raw.FactPageCount; i++ {
					page, err := s.readInferredFactPage(r, id, i)
					if err != nil {
						return err
					}
					facts = append(facts, page.Facts...)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, fact := range facts {
				if fact.ID == confirmed.ID {
					found = true
					if fact.State != knowledge.Confirmed || fact.Text != confirmed.Text || !slices.Equal(fact.Sources, confirmed.Sources) {
						t.Fatal("explicit fact confirmation changed", fact)
					}
				}
			}
			if !found {
				t.Fatal("explicit confirmation retired")
			}
		}
	}
	if saved, found, err := s.GetTask(ctx, item.ID); err != nil || !found || !reflect.DeepEqual(saved, item) {
		t.Fatal("retirement changed task or native delivery intent", saved, found, err)
	}
	if proof, found, err := s.GetObservation(ctx, sources[0]); err != nil || !found || !strings.Contains(proof.Text(), "revision 1") {
		t.Fatal("immutable proof lost", found, err)
	}
	if err := s.DeleteNoteDocument(ctx, doc.ID, doc.Revision); err != nil {
		t.Fatal("whole-note erasure failed after retirement", err)
	}
	for _, sourceID := range sources {
		if _, found, err := s.GetEnrichmentProgress(ctx, sourceID); err != nil || found {
			t.Fatal("erasure left progress", sourceID, found, err)
		}
	}
	for _, name := range names {
		if _, found, err := s.GetInferredKnowledge(ctx, enrich.EntityID(knowledge.Project, name, "sh.blur.notes", "local")); err != nil || found {
			t.Fatal("erasure left subject", name, found, err)
		}
	}
}

func TestNoteRetirementKeepsSharedAndSupersededSupport(t *testing.T) {
	for _, mode := range []string{"shared", "supersedes"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xc1), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
			old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
			if err != nil {
				t.Fatal(err)
			}
			enrichNote := func(source, text string) {
				t.Helper()
				chunk := enrich.Chunk{SourceID: source, ModelKey: enrich.ModelKey("shared-note"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: source}}}
				if err := s.ApplyEnrichment(ctx, chunk); err != nil {
					t.Fatal(err)
				}
			}
			enrichNote(old.SourceID, "Atlas old evidence.")
			current, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas current evidence.", at.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			enrichNote(current.SourceID, "Atlas current evidence.")
			id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
			oldFact := enrich.FactID(old.SourceID, "Atlas old evidence.")
			currentFact := enrich.FactID(current.SourceID, "Atlas current evidence.")
			if err := s.inferredUpdate(ctx, func(tx *Tx) error {
				record, found, err := s.readInferredRecord(tx.writer, id)
				if err != nil || !found {
					return fmt.Errorf("missing entity: %v", err)
				}
				for i := 0; i < record.FactPageCount; i++ {
					page, err := s.readInferredFactPage(tx.writer, id, i)
					if err != nil {
						return err
					}
					for j := range page.Facts {
						if mode == "shared" && page.Facts[j].ID == oldFact {
							page.Facts[j].Sources = append(page.Facts[j].Sources, knowledge.Source{ID: current.SourceID})
						}
						if mode == "supersedes" && page.Facts[j].ID == currentFact {
							page.Facts[j].Supersedes = []string{old.SourceID}
						}
					}
					if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true); err != nil {
				t.Fatal(err)
			}
			progress, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
			if err != nil || !found || !slices.Contains(progress.Entities, id) {
				t.Fatalf("removed protected source receipt: %+v found=%t err=%v", progress, found, err)
			}
			if err := s.view(ctx, func(r bolt.Reader) error {
				record, _, err := s.readInferredRecord(r, id)
				if err != nil {
					return err
				}
				var facts []knowledge.Fact
				for i := 0; i < record.FactPageCount; i++ {
					page, err := s.readInferredFactPage(r, id, i)
					if err != nil {
						return err
					}
					facts = append(facts, page.Facts...)
				}
				if mode == "shared" && !slices.ContainsFunc(facts, func(f knowledge.Fact) bool { return f.ID == oldFact && len(f.Sources) == 2 }) {
					return fmt.Errorf("shared fact was removed: %+v", facts)
				}
				if mode == "supersedes" && !slices.ContainsFunc(facts, func(f knowledge.Fact) bool { return f.ID == currentFact && slices.Contains(f.Supersedes, old.SourceID) }) {
					return fmt.Errorf("supersession edge was removed: %+v", facts)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNoteRetirementAdvancesPastCurrentSourcePrefixAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xc2)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("retirement-prefix"), End: len(old.Text), Next: len(old.Text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: old.Text, SourceID: old.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	current, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas revised evidence.", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		record.Sources = nil
		for i := 1; i <= knowledge.MaxFacts; i++ {
			record.Sources = append(record.Sources, fmt.Sprintf("%064x", i))
		}
		record.SourceCount = knowledge.MaxFacts + 1
		record.SourcePageCount = 1
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 0), mustJSON(inferredSourcePage{EntityID: id, Index: 0, Sources: []string{old.SourceID}})); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	if changed, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true); err != nil || changed {
		t.Fatalf("first bounded step: changed=%t err=%v", changed, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found || record.RetireSourceOffset != knowledge.MaxFacts {
			return fmt.Errorf("continuation did not survive reopen: %+v %v", record, err)
		}
		// Start a fresh production sweep; the coordinator must keep stepping
		// without relying on a future enrichment chunk to resume it.
		record.RetireSourceOffset = 0
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	currentChunk := enrich.Chunk{SourceID: current.SourceID, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas"}}}
	if changed, err := s.retireSupersededNoteClaims(ctx, currentChunk, true); err != nil || !changed {
		t.Fatalf("coordinator did not advance past prefix: changed=%t err=%v", changed, err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found || slices.Contains(progress.Entities, id) {
		t.Fatalf("obsolete receipt was not retired: %+v found=%t err=%v", progress, found, err)
	}
}

func TestNoteRetirementKeepsAttributionForOverflowSources(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xc3), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("retirement-attribution"), End: len(old.Text), Next: len(old.Text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: old.Text, SourceID: old.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	current, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas current evidence.", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		record.SourcePageCount, record.SourceCount = 2, 2
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 0), mustJSON(inferredSourcePage{EntityID: id, Index: 0, Sources: []string{current.SourceID}})); err != nil {
			return err
		}
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 1), mustJSON(inferredSourcePage{EntityID: id, Index: 1, Sources: []string{}})); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	if changed, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true); err != nil || !changed {
		t.Fatalf("retirement failed: changed=%t err=%v", changed, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		if record.SourceCount != 1 || record.Entity.Inference == nil || record.Entity.Inference.AppID != "sh.blur.notes" || record.Entity.Inference.Domain != "local" {
			return fmt.Errorf("overflow attribution lost: %+v", record)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNoteRetirementPreservesLegacyDuplicateSourceLinks(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xc5), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("retirement-duplicate"), End: len(old.Text), Next: len(old.Text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: old.Text, SourceID: old.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas current evidence.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		record.SourcePageCount = 1
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 0), mustJSON(inferredSourcePage{EntityID: id, Index: 0, Sources: []string{old.SourceID}})); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	if changed, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true); err != nil || changed {
		t.Fatalf("unsafe duplicate-source retirement: changed=%t err=%v", changed, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		_, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("duplicate-source subject damaged: found=%t err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExistingLongNoteHistoryRecoversCurrentFactAfterOneUpdate(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xc8)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var doc notes.Document
	var firstID string
	const revisions = 251
	for revision := 1; revision <= revisions; revision++ {
		text := fmt.Sprintf("Atlas revision %03d uses Go.", revision)
		if revision == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatal(revision, err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("existing-note-history"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if revision < revisions {
			err = s.applyEnrichmentAfterReset(ctx, chunk, nil)
		} else {
			err = s.ApplyEnrichment(ctx, chunk)
		}
		if err != nil {
			t.Fatal(revision, err)
		}
		if revision == 1 {
			firstID = doc.SourceID
			entity, found, err := s.GetInferredKnowledge(ctx, enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local"))
			if err != nil || !found || len(entity.Facts) != 1 {
				t.Fatal(entity, found, err)
			}
			if err := s.ConfirmInferredFact(ctx, entity.ID, entity.Facts[0]); err != nil {
				t.Fatal(err)
			}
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
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || entity.FactsHasMore || len(entity.Facts) != 1 || entity.Facts[0].Sources[0].ID != doc.SourceID {
		t.Fatalf("current revision still hidden: entity=%+v found=%t err=%v", entity, found, err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, firstID)
	if err != nil || !found || !slices.Contains(progress.Entities, id) {
		t.Fatalf("confirmed source receipt lost: %+v found=%t err=%v", progress, found, err)
	}
}

func TestNoteRetirementAdvancesAfterSuccessfulBatchPastCurrentPrefix(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xc9), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var doc notes.Document
	var chunk enrich.Chunk
	for revision := 1; revision <= 64; revision++ {
		text := fmt.Sprintf("Atlas revision %03d uses Go.", revision)
		if revision == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatal(revision, err)
		}
		chunk = enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("mixed-source-prefix"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
			t.Fatal(revision, err)
		}
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing entity: %v", err)
		}
		oldSources := slices.DeleteFunc(slices.Clone(record.Sources), func(sourceID string) bool { return sourceID == doc.SourceID })
		record.Sources = nil
		for i := 1; i <= 127; i++ {
			sourceID := fmt.Sprintf("%064x", i)
			record.Sources = append(record.Sources, sourceID)
			progress := enrich.Progress{SourceID: sourceID, ModelKey: enrich.ModelKey("current-prefix"), Complete: true, Entities: []string{id}}
			if err := tx.putEnrichmentProgress(progress); err != nil {
				return err
			}
		}
		record.SourceCount = len(record.Sources) + len(oldSources) + 1
		for start := 0; start < len(oldSources); start += inferredSourcePageSize {
			pageIndex := record.SourcePageCount
			page := inferredSourcePage{EntityID: id, Index: pageIndex, Sources: oldSources[start:min(start+inferredSourcePageSize, len(oldSources))]}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, pageIndex), mustJSON(page)); err != nil {
				return err
			}
			record.SourcePageCount++
		}
		currentPage := inferredSourcePage{EntityID: id, Index: record.SourcePageCount, Sources: []string{doc.SourceID}}
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, currentPage.Index), mustJSON(currentPage)); err != nil {
			return err
		}
		record.SourcePageCount++
		for i := 0; i < 100; i++ {
			fact := knowledge.Fact{ID: fmt.Sprintf("authored-%03d", i), Text: fmt.Sprintf("Atlas user-authored detail %03d.", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
			if err := tx.appendInferredFact(&record, fact); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	changed, err := s.retireSupersededNoteClaims(ctx, chunk, false)
	if err != nil || !changed {
		t.Fatalf("retirement failed: changed=%t err=%v", changed, err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || entity.FactsHasMore || len(entity.Facts) != 101 {
		t.Fatalf("current-prefix search stalled: facts=%d more=%t found=%t err=%v", len(entity.Facts), entity.FactsHasMore, found, err)
	}
}

func TestNoteRetirementBatchKeepsConfirmedSourceAndOtherReceiptState(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xca), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	text := "Atlas owns the parser. Beacon owns the release."
	old, err := s.CreateNoteDocument(ctx, text, at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("confirmed-batch"), End: len(text), Next: len(text), Complete: true, CompactionVersion: 1, Compaction: "Atlas owns the parser. Beacon owns the release.", Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas owns the parser.", SourceID: old.SourceID}, {Kind: knowledge.Project, Name: "Beacon", Fact: "Beacon owns the release.", SourceID: old.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 {
		t.Fatal(entity, found, err)
	}
	confirmed := entity.Facts[0]
	if err := s.ConfirmInferredFact(ctx, id, confirmed); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		fact := knowledge.Fact{ID: "old-proposed", Text: "Atlas has an obsolete tentative detail.", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: old.SourceID}}}
		if err := tx.appendInferredFact(&record, fact); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	before, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found || len(before.Entities) != 2 || before.CompactionVersion != 1 {
		t.Fatal(before, found, err)
	}
	if _, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas and Beacon have revised plans.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	changed, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true)
	if err != nil || !changed {
		t.Fatalf("batch did not retire proposed claim: changed=%t err=%v", changed, err)
	}
	after, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found || !reflect.DeepEqual(before, after) {
		t.Fatalf("confirmed receipt changed: before=%+v after=%+v found=%t err=%v", before, after, found, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		var facts []knowledge.Fact
		facts = append(facts, record.Entity.Facts...)
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			facts = append(facts, page.Facts...)
		}
		if len(facts) != 1 || facts[0].ID != confirmed.ID || facts[0].State != knowledge.Confirmed || !slices.Equal(facts[0].Sources, confirmed.Sources) {
			return fmt.Errorf("confirmed fact or source changed: %+v", facts)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNoteRetirementBatchRollsBackOnInconsistentFactCount(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xcc), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("retirement-rollback"), End: len(old.Text), Next: len(old.Text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: old.Text, SourceID: old.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas current evidence.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		record.FactCount++ // Simulate authenticated but inconsistent metadata.
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	before, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found {
		t.Fatal(before, found, err)
	}
	var original inferredRecord
	var originalPage inferredFactPage
	if err := s.view(ctx, func(r bolt.Reader) error {
		var err error
		original, _, err = s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		originalPage, err = s.readInferredFactPage(r, id, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true); err == nil {
		t.Fatal("inconsistent count committed retirement")
	}
	after, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found || !reflect.DeepEqual(before, after) {
		t.Fatalf("receipt changed after rollback: before=%+v after=%+v err=%v", before, after, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, _, err := s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		page, err := s.readInferredFactPage(r, id, 0)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(record, original) || !reflect.DeepEqual(page, originalPage) {
			return fmt.Errorf("failed batch changed subject or fact page")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNoteRetirementBatchFitsPhysicalLimitsWithLargeFactsAndReceipts(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xcd), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var doc notes.Document
	var sourceIDs []string
	for revision := 1; revision <= 32; revision++ {
		text := fmt.Sprintf("Atlas revision %03d uses Go.", revision)
		if revision == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("large-retirement"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
			t.Fatal(err)
		}
		sourceIDs = append(sourceIDs, doc.SourceID)
	}
	if _, err := s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, "Atlas has a newer note.", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing subject: %v", err)
		}
		var supersedes []string
		for i := 1; i <= 26; i++ {
			supersedes = append(supersedes, fmt.Sprintf("%064x", i))
		}
		for pageIndex, sourceID := range sourceIDs {
			page := inferredFactPage{EntityID: id, Index: pageIndex}
			for i := 0; i < inferredFactPageSize; i++ {
				fact := knowledge.Fact{ID: fmt.Sprintf("fact-%d-%d", pageIndex, i), Text: strings.Repeat("x", knowledge.MaxTextBytes), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: supersedes}
				if i == 0 {
					fact.State, fact.Sources, fact.Supersedes = knowledge.Proposed, []knowledge.Source{{ID: sourceID}}, nil
				}
				page.Facts = append(page.Facts, fact)
			}
			encoded := mustJSON(page)
			if len(encoded) > inferredFactPageBytes || len(encoded) < inferredFactPageBytes-4096 {
				return fmt.Errorf("page is not near the physical limit: %d", len(encoded))
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, pageIndex), encoded); err != nil {
				return err
			}
			progress, found, err := s.readEnrichmentProgress(tx.writer, sourceID)
			if err != nil || !found {
				return fmt.Errorf("missing progress: %v", err)
			}
			for i := 0; i < enrich.MaxSourceEntities-1; i++ {
				progress.Entities = append(progress.Entities, enrich.EntityID(knowledge.Project, fmt.Sprintf("Other %d", i), "other.app", "example.com"))
			}
			if err := tx.putEnrichmentProgress(progress); err != nil {
				return err
			}
		}
		record.FactPageCount, record.FactCount = len(sourceIDs), len(sourceIDs)*inferredFactPageSize
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	changed, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, true)
	if err != nil || !changed {
		t.Fatalf("large batch exceeded transaction budget: changed=%t err=%v", changed, err)
	}
	for _, sourceID := range sourceIDs {
		progress, found, err := s.GetEnrichmentProgress(ctx, sourceID)
		if err != nil || !found || len(progress.Entities) != enrich.MaxSourceEntities-1 || slices.Contains(progress.Entities, id) || !progress.Complete {
			t.Fatalf("receipt damaged: %+v found=%t err=%v", progress, found, err)
		}
	}
}
