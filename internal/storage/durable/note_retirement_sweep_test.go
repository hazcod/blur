package durable

import (
	"context"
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

func TestNoteRetirementSweepRecoversOldHistoryAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xd7)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	var doc notes.Document
	var firstSource string
	const revisions = 251
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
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
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("old-note-history"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		// Reproduce a store written before opportunistic retirement existed.
		if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
			t.Fatal(revision, err)
		}
		if revision == 1 {
			firstSource = doc.SourceID
			entity, found, err := s.GetInferredKnowledge(ctx, id)
			if err != nil || !found || len(entity.Facts) != 1 {
				t.Fatal(entity, found, err)
			}
			if err := s.ConfirmInferredFact(ctx, id, entity.Facts[0]); err != nil {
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
	before, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || found && len(before.Facts) != 0 {
		t.Fatalf("fixture did not hide the current claim: %+v %t %v", before, found, err)
	}
	// Name lookup must preserve a resumable subject even when every fact in
	// its first physical window belongs to an obsolete note revision.
	byName, err := s.FindInferredKnowledge(ctx, "Atlas")
	if err != nil || len(byName) != 1 || byName[0].ID != id || !byName[0].FactsHasMore || byName[0].FactsNext == "" {
		t.Fatalf("name lookup lost deferred subject: %+v %v", byName, err)
	}
	byNames, more, err := s.FindInferredKnowledgeByNamesInScope(ctx, []string{"Atlas"}, 4, nil, nil)
	if err != nil || !more || len(byNames) != 1 || byNames[0].ID != id || !byNames[0].FactsHasMore || byNames[0].FactsNext == "" {
		t.Fatalf("batch name lookup lost deferred subject: %+v more=%t %v", byNames, more, err)
	}
	byPart, more, err := s.FindInferredKnowledgeByNamePartsInScope(ctx, []string{"Atlas"}, 4, nil, nil, []knowledge.Kind{knowledge.Project}, nil)
	if err != nil || !more || len(byPart) != 1 || byPart[0].ID != id || !byPart[0].FactsHasMore || byPart[0].FactsNext == "" {
		t.Fatalf("name-part lookup lost deferred subject: %+v more=%t %v", byPart, more, err)
	}
	if got, candidates, facts, err := s.FindInferredKnowledgeByNamesDetailedInScope(ctx, []string{"Atlas"}, 4, nil, nil); err != nil || candidates || !facts || len(got) != 1 || got[0].ID != id {
		t.Fatalf("exact discovery did not distinguish deferred facts: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
	if got, candidates, facts, err := s.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, []string{"Atlas"}, 4, nil, nil, []knowledge.Kind{knowledge.Project}, nil); err != nil || candidates || !facts || len(got) != 1 || got[0].ID != id {
		t.Fatalf("part discovery did not distinguish deferred facts: %+v candidates=%t facts=%t err=%v", got, candidates, facts, err)
	}
	// Even before background repair, bounded snapshot reads can advance past
	// obsolete revisions and recover the current claim without reviving them.
	for _, cfg := range []struct{ ops, limit, maxPages int }{{64, 16, 100}, {384, 64, 4}} {
		var revision, cursor string
		var current []knowledge.Fact
		for step := 0; ; step++ {
			if step >= cfg.maxPages {
				t.Fatalf("snapshot did not reach current revision within %d pages at %d operations", cfg.maxPages, cfg.ops)
			}
			page, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{After: cursor, Revision: revision, Limit: cfg.limit, MaxReadOps: cfg.ops, MaxReadBytes: 6 << 20})
			if err != nil {
				t.Fatalf("bounded note snapshot %d: %v", step, err)
			}
			if page.Revision == "" || revision != "" && page.Revision != revision {
				t.Fatalf("inconsistent snapshot revision: %+v", page)
			}
			revision = page.Revision
			current = append(current, page.Facts...)
			if !page.HasMore {
				break
			}
			if page.Next == "" || page.Next == cursor {
				t.Fatalf("snapshot failed to advance: %+v", page)
			}
			cursor = page.Next
		}
		if len(current) != 1 || len(current[0].Sources) != 1 || current[0].Sources[0].ID != doc.SourceID {
			t.Fatalf("snapshot failed to recover only the current note: %+v", current)
		}
	}
	maintenance, ok := any(s).(interface {
		ResumeNoteClaimRetirement(context.Context) (bool, bool, bool, error)
	})
	if !ok {
		t.Fatal("store has no model-free note retirement sweep after reopen")
	}
	var entity knowledge.Entity
	for steps := 0; ; steps++ {
		if steps > 10 {
			t.Fatal("sweep failed to recover current note")
		}
		_, _, _, err = maintenance.ResumeNoteClaimRetirement(ctx)
		if err != nil {
			t.Fatal(err)
		}
		entity, found, err = s.GetInferredKnowledge(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if found && !entity.FactsHasMore && len(entity.Facts) == 1 && entity.Facts[0].Sources[0].ID == doc.SourceID {
			break
		}
	}

	progress, found, err := s.GetEnrichmentProgress(ctx, firstSource)
	if err != nil || !found || !slices.Contains(progress.Entities, id) {
		t.Fatalf("confirmed receipt lost: %+v %t %v", progress, found, err)
	}
	confirmed := false
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found {
			return err
		}
		facts := slices.Clone(record.Entity.Facts)
		for page := 0; page < record.FactPageCount; page++ {
			stored, err := s.readInferredFactPage(r, id, page)
			if err != nil {
				return err
			}
			facts = append(facts, stored.Facts...)
		}
		for _, fact := range facts {
			if len(fact.Sources) == 1 && fact.Sources[0].ID == firstSource && fact.State == knowledge.Confirmed {
				confirmed = true
			}
		}
		return nil
	}); err != nil || !confirmed {
		t.Fatalf("confirmed claim lost: confirmed=%t err=%v", confirmed, err)
	}
}

func TestNoteRetirementSweepContinuesAfterCursorSubjectIsDeleted(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xd8), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"Atlas", "Beacon"} {
		text := name + " uses Go."
		doc, err := s.CreateNoteDocument(ctx, text, at)
		if err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("sweep-erasure"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: name, Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	more, changed, incomplete, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !more || changed || incomplete {
		t.Fatal(more, changed, incomplete, err)
	}
	var first string
	if err := s.view(ctx, func(r bolt.Reader) error { var e error; first, e = s.readNoteRetirementCursor(r); return e }); err != nil || first == "" {
		t.Fatal(first, err)
	}
	if err := s.DeleteInferredKnowledge(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		var e error
		firstAfter, e := s.readNoteRetirementCursor(r)
		if firstAfter != "" {
			t.Fatalf("erased cursor retained: %q", firstAfter)
		}
		return e
	}); err != nil {
		t.Fatal(err)
	}
	more, changed, incomplete, err = s.ResumeNoteClaimRetirement(ctx)
	if err != nil || more || changed || incomplete {
		t.Fatal(more, changed, incomplete, err)
	}
	if _, found, err := s.GetInferredKnowledge(ctx, first); err != nil || found {
		t.Fatalf("erased subject returned: %t %v", found, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, _, err := s.ResumeNoteClaimRetirement(cancelled); err == nil {
		t.Fatal("cancelled sweep succeeded")
	}

}

func TestNoteRetirementSweepResumesDirectoryAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xd9)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"Atlas", "Beacon", "Orion"} {
		text := name + " uses Go."
		doc, err := s.CreateNoteDocument(ctx, text, at)
		if err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("resume-directory"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: name, Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	type resumable interface {
		ResumeNoteClaimRetirement(context.Context) (bool, bool, bool, error)
	}
	worker, ok := any(s).(resumable)
	if !ok {
		t.Fatal("store has no restart-safe retirement directory sweep")
	}
	more, changed, incomplete, err := worker.ResumeNoteClaimRetirement(ctx)
	if err != nil || !more || changed || incomplete {
		t.Fatal(more, changed, incomplete, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	worker = any(s).(resumable)
	more, _, _, err = worker.ResumeNoteClaimRetirement(ctx)
	if err != nil || !more {
		t.Fatal("second subject lost after reopen", more, err)
	}
	more, _, _, err = worker.ResumeNoteClaimRetirement(ctx)
	if err != nil || more {
		t.Fatal("directory scan restarted instead of reaching third subject", more, err)
	}
}

func TestNoteRetirementSweepMovesPastCorruptSubject(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xda), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	for _, name := range []string{"Atlas", "Beacon"} {
		text := name + " uses Go."
		doc, err := s.CreateNoteDocument(ctx, text, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("sweep-corrupt"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: name, Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	var first string
	if err := s.view(ctx, func(r bolt.Reader) error {
		entries, _, err := r.Scan([]byte{groupOrder, kindInferredEntity}, nil, 1, 1024)
		if err != nil {
			return err
		}
		defer clearBoltEntries(entries)
		order, err := s.decodeInferredOrder(kindInferredEntity, entries[0].Key, entries[0].Value)
		first = order.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error { return tx.putIndexValueLocked(inferredEntityNS, first, []byte("invalid")) }); err != nil {
		t.Fatal(err)
	}
	more, _, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err == nil || !more {
		t.Fatalf("corruption was not surfaced: more=%t err=%v", more, err)
	}
	more, _, _, err = s.ResumeNoteClaimRetirement(ctx)
	if err != nil || more {
		t.Fatalf("corrupt subject blocked the next subject: more=%t err=%v", more, err)
	}
}

func TestCorruptRetirementCursorDoesNotBlockSubjectErasure(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xdb), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	text := "Atlas uses Go."
	doc, err := s.CreateNoteDocument(ctx, text, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("bad-sweep-cursor"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		return tx.putIndexValueLocked(inferredMetaNS, noteRetirementCursorID, []byte("invalid"))
	}); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.DeleteInferredKnowledge(ctx, id); err != nil {
		t.Fatalf("disposable maintenance cursor blocked erasure: %v", err)
	}
	if _, found, err := s.GetInferredKnowledge(ctx, id); err != nil || found {
		t.Fatal(found, err)
	}
	if _, _, _, err := s.ResumeNoteClaimRetirement(ctx); err != nil {
		t.Fatalf("corrupt cursor was not cleared: %v", err)
	}
}

func TestRetirementSweepRepairsCorruptCursor(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xdc), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		return tx.putIndexValueLocked(inferredMetaNS, noteRetirementCursorID, []byte("invalid"))
	}); err != nil {
		t.Fatal(err)
	}
	if more, _, _, err := s.ResumeNoteClaimRetirement(ctx); err != nil || more {
		t.Fatal("disposable cursor blocked recovery", more, err)
	}
}
