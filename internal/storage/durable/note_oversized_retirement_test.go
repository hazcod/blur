package durable

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestFullOversizedNoteFactPagesRecoverCurrentAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xee)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old note.", at)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(source, text string) {
		t.Helper()
		err := s.applyEnrichmentAfterReset(ctx, enrich.Chunk{SourceID: source, ModelKey: enrich.ModelKey("full-note-pages"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: source}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	apply(old.SourceID, "Atlas old note.")
	current, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas current note.", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	apply(current.SourceID, "Atlas current note.")
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	protected := []knowledge.Fact{
		{ID: "old-confirmed", Text: "confirmed", State: knowledge.Confirmed, Sources: []knowledge.Source{{ID: old.SourceID}}},
		{ID: "correction", Text: "corrected", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: []string{old.SourceID}},
		{ID: "shared", Text: "shared", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: old.SourceID}, {ID: current.SourceID}}},
	}
	currentFact := knowledge.Fact{ID: "current", Text: "current fact", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: current.SourceID}}}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		for i := 0; i < 35; i++ {
			page := inferredFactPage{EntityID: id, Index: i}
			for j := 0; j < inferredFactPageSize; j++ {
				page.Facts = append(page.Facts, knowledge.Fact{ID: fmt.Sprintf("old-%03d", i*inferredFactPageSize+j), Text: fmt.Sprintf("old fact %d %d", i, j), State: knowledge.Proposed, Sources: []knowledge.Source{{ID: old.SourceID}}})
			}
			if i == 0 {
				copy(page.Facts, protected)
			}
			if i == 34 {
				page.Facts[7] = currentFact
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record.Entity.Facts = nil
		record.FactPagesVersion = 1
		record.FactPageCount = 35
		record.FactCount = 35 * inferredFactPageSize
		if err := rotateInferredFactCursor(&record); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	hasCurrent := func() bool {
		t.Helper()
		entity, found, err := s.GetInferredKnowledge(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return found && slices.ContainsFunc(entity.Facts, func(f knowledge.Fact) bool { return f.ID == currentFact.ID })
	}
	if hasCurrent() {
		t.Fatal("fixture did not hide current fact")
	}
	_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !changed {
		t.Fatalf("full obsolete page was not retired: %t %v", changed, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 150 && !hasCurrent(); step++ {
		if _, _, _, err := s.ResumeNoteClaimRetirement(ctx); err != nil {
			t.Fatal(step, err)
		}
	}
	if !hasCurrent() {
		t.Fatal("current note remained hidden behind full obsolete pages")
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %v", err)
		}
		var facts []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			facts = append(facts, page.Facts...)
		}
		for _, p := range protected {
			if !slices.ContainsFunc(facts, func(f knowledge.Fact) bool { return f.ID == p.ID }) {
				return fmt.Errorf("protected fact missing: %s", p.ID)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found || !slices.Contains(progress.Entities, id) {
		t.Fatal("protected receipt missing", progress, found, err)
	}
	if err := s.DeleteNoteDocument(ctx, current.ID, current.Revision); err != nil {
		t.Fatal("whole-note erasure after incremental retirement:", err)
	}
	for _, source := range []string{old.SourceID, current.SourceID} {
		if _, found, err := s.GetEnrichmentProgress(ctx, source); err != nil || found {
			t.Fatal("erasure left a source receipt", source, found, err)
		}
	}
}

func TestOversizedNoteFactRetirementPreservesUserDecisionsAndSuppressedReceipts(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xef), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old note.", at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("preserve-decisions"), End: 15, Next: 15, Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas old note.", SourceID: old.SourceID}}}
	if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
		t.Fatal(err)
	}
	current, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas new note.", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	base := func(id string, state knowledge.State) knowledge.Fact {
		return knowledge.Fact{ID: id, Text: id, State: state, Sources: []knowledge.Source{{ID: old.SourceID}}}
	}
	proposed := base("proposed", knowledge.Proposed)
	deterministic := base("deterministic", knowledge.Deterministic)
	dismissed := base("dismissed", knowledge.Dismissed)
	confirmed := base("confirmed", knowledge.Confirmed)
	correcting := base("superseding", knowledge.Proposed)
	correcting.Supersedes = []string{old.SourceID}
	shared := base("shared", knowledge.Proposed)
	shared.Sources = append(shared.Sources, knowledge.Source{ID: current.SourceID})
	authored := base("authored", knowledge.Proposed)
	authored.Sources[0] = knowledge.Source{UserAuthored: true}
	nonnote := base("non-note", knowledge.Proposed)
	nonnote.Sources[0].ID = fmt.Sprintf("%064x", 12345)
	facts := []knowledge.Fact{proposed, deterministic, dismissed, confirmed, correcting, shared, authored, nonnote}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: facts})); err != nil {
			return err
		}
		record.FactPageCount = 1
		record.FactCount = len(facts)
		record.FactPagesVersion = 1
		record.Entity.Facts = nil
		progress, found, err := s.readEnrichmentProgress(tx.writer, old.SourceID)
		if err != nil || !found {
			return fmt.Errorf("missing receipt: %v", err)
		}
		progress.Suppressed = true
		if err := tx.putEnrichmentProgress(progress); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	step := func() (bool, error) {
		var changed bool
		err := s.inferredUpdate(ctx, func(tx *Tx) error {
			record, _, err := s.readInferredRecord(tx.writer, id)
			if err != nil {
				return err
			}
			changed, _, err = tx.retireOversizedNoteFactPage(&record)
			return err
		})
		return changed, err
	}
	if changed, err := step(); err != nil || changed {
		t.Fatal("suppressed fact was retired", changed, err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		progress, _, err := s.readEnrichmentProgress(tx.writer, old.SourceID)
		if err != nil {
			return err
		}
		progress.Suppressed = false
		return tx.putEnrichmentProgress(progress)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		return tx.putIndexValueLocked(noteDocumentSourceNS, old.SourceID, mustJSON(noteDocumentSource{ID: old.ID, Revision: current.Revision + 1}))
	}); err != nil {
		t.Fatal(err)
	}
	if changed, err := step(); err != nil || changed {
		t.Fatal("a future revision was treated as obsolete", changed, err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putIndexValueLocked(noteDocumentSourceNS, old.SourceID, mustJSON(noteDocumentSource{ID: old.ID, Revision: old.Revision})); err != nil {
			return err
		}
		progress, _, err := s.readEnrichmentProgress(tx.writer, old.SourceID)
		if err != nil {
			return err
		}
		progress.Entities = nil
		return tx.putEnrichmentProgress(progress)
	}); err != nil {
		t.Fatal(err)
	}
	if changed, err := step(); err == nil || changed {
		t.Fatal("missing reverse receipt was accepted", changed, err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		progress, _, err := s.readEnrichmentProgress(tx.writer, old.SourceID)
		if err != nil {
			return err
		}
		progress.Entities = []string{id}
		return tx.putEnrichmentProgress(progress)
	}); err != nil {
		t.Fatal(err)
	}
	if changed, err := step(); err != nil || !changed {
		t.Fatal("obsolete proposal was not retired", changed, err)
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
		if record.FactCount != len(facts)-1 || !reflect.DeepEqual(page.Facts, facts[1:]) {
			return fmt.Errorf("user decisions changed: %+v", page.Facts)
		}
		progress, found, err := s.readEnrichmentProgress(r, old.SourceID)
		if err != nil || !found || !slices.Contains(progress.Entities, id) {
			return fmt.Errorf("receipt changed: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOversizedFactPackingAdvancesWithFullSourceDirectory(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf0), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	current := knowledge.Fact{ID: "current", Text: "current", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < 35; i++ {
			page := inferredFactPage{EntityID: id, Index: i}
			if i == 34 {
				page.Facts = []knowledge.Fact{current}
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			for j := 0; j < inferredSourcePageSize; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactCount: 1, FactPageCount: 35, SourceCount: 9 * inferredSourcePageSize, SourcePageCount: 9}, false)
	}); err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 20; step++ {
		if _, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, false); err != nil {
			t.Fatal(step, err)
		}
		var found bool
		if err := s.view(ctx, func(r bolt.Reader) error {
			page, err := s.readInferredFactPage(r, id, 0)
			if err == nil {
				found = slices.ContainsFunc(page.Facts, func(f knowledge.Fact) bool { return f.ID == current.ID })
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if found {
			return
		}
	}
	t.Fatal("full source directory blocked fact-page reclamation")
}
