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

func TestSparseSourcePagesRecoverNoteHistoryAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe1)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var doc notes.Document
	var firstSource string
	for revision := 1; revision <= 145; revision++ {
		text := fmt.Sprintf("Atlas revision %03d uses Go.", revision)
		if revision == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatal(revision, err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("sparse-sources"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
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
	// Reproduce an older sparse layout while keeping every original source.
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found || record.SourcePageCount != 1 {
			t.Fatalf("fixture: %+v %t %v", record, found, err)
		}
		page, err := s.readInferredSourcePage(tx.writer, id, 0)
		if err != nil {
			return err
		}
		page.Index = 8
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 8), mustJSON(page)); err != nil {
			return err
		}
		for i := 0; i < 8; i++ {
			empty := inferredSourcePage{EntityID: id, Index: i, Sources: []string{}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(empty)); err != nil {
				return err
			}
		}
		record.SourcePageCount = 9
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !changed {
		t.Fatalf("sparse source pages were not reclaimed: changed=%t err=%v", changed, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 8 {
			return fmt.Errorf("reclaimed page count: %d found=%t err=%v", record.SourcePageCount, found, err)
		}
		page, err := s.readInferredSourcePage(r, id, 0)
		if err != nil || !slices.Contains(page.Sources, doc.SourceID) {
			return fmt.Errorf("current source lost in page move: %v %v", page, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 5; step++ {
		if _, _, _, err := s.ResumeNoteClaimRetirement(ctx); err != nil {
			t.Fatal(err)
		}
		entity, found, err := s.GetInferredKnowledge(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if found && !entity.FactsHasMore && len(entity.Facts) == 1 && entity.Facts[0].Sources[0].ID == doc.SourceID {
			progress, found, err := s.GetEnrichmentProgress(ctx, firstSource)
			if err != nil || !found || !slices.Contains(progress.Entities, id) {
				t.Fatal("confirmed receipt lost", progress, found, err)
			}
			return
		}
	}
	t.Fatal("sparse old source pages still hide the current note")
}

func TestSourcePageReclaimWrapsToEarlierEmptyPage(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe2)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var ids []string
	for i := 0; i < 9; i++ {
		text := fmt.Sprintf("Atlas current note %02d uses Go.", i)
		doc, err := s.CreateNoteDocument(ctx, text, at.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, doc.SourceID)
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("reclaim-wrap"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	allIDs := slices.Clone(ids)
	for i := 0; i < 63; i++ {
		allIDs = append(allIDs, fmt.Sprintf("%064x", 1000+i))
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		record.Sources = nil
		record.SourcePageCount = 10
		record.SourceCount = len(allIDs)
		record.ReclaimSourcePage = 8
		for i := 0; i < 10; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{}}
			if i > 0 {
				page.Sources = []string{ids[i-1]}
			}
			if i == 8 {
				page.Sources = append(page.Sources, allIDs[len(ids):]...)
				slices.Sort(page.Sources)
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	firstPage, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || !firstPage.HasMore || firstPage.Next == "" {
		t.Fatalf("fixture has no fact continuation: %+v %v", firstPage, err)
	}
	continuedBefore, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: firstPage.Next, Limit: 1})
	if err != nil || len(continuedBefore.Facts) != 1 {
		t.Fatalf("fact continuation before reclamation: %+v %v", continuedBefore, err)
	}
	changed, err := s.retireNoteEntity(ctx, id, true)
	if err != nil || !changed {
		t.Fatalf("scan did not wrap to empty prefix: %t %v", changed, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	continuedAfter, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: firstPage.Next, Limit: 1})
	if err != nil || len(continuedAfter.Facts) != 1 || continuedAfter.Facts[0].ID != continuedBefore.Facts[0].ID {
		t.Fatalf("fact continuation changed after source page move: %+v %v", continuedAfter, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 8 || record.SourceCount != len(allIDs) {
			return fmt.Errorf("record after reclamation: %+v %t %v", record, found, err)
		}
		var got []string
		for i := 0; i < record.SourcePageCount; i++ {
			page, err := s.readInferredSourcePage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Sources...)
		}
		slices.Sort(got)
		want := slices.Clone(allIDs)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("source links changed: got %v want %v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, source := range ids {
		progress, found, err := s.GetEnrichmentProgress(ctx, source)
		if err != nil || !found || !slices.Contains(progress.Entities, id) {
			t.Fatal("reverse receipt changed", source, progress, found, err)
		}
	}
}

func TestSourcePageReclaimRollsBackOnCorruptTail(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe3), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	text := "Atlas uses Go."
	doc, err := s.CreateNoteDocument(ctx, text, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("corrupt-source-tail"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		for i := 0; i < 8; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, 8), []byte("invalid")); err != nil {
			return err
		}
		record.SourcePageCount = 9
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ResumeNoteClaimRetirement(ctx); err == nil {
		t.Fatal("corrupt tail was accepted")
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 9 || record.SourceCount != 1 || !slices.Contains(record.Sources, doc.SourceID) {
			return fmt.Errorf("subject changed: %+v %t %v", record, found, err)
		}
		page, err := s.readInferredSourcePage(r, id, 0)
		if err != nil || len(page.Sources) != 0 {
			return fmt.Errorf("empty page changed: %+v %v", page, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, doc.SourceID)
	if err != nil || !found || !slices.Contains(progress.Entities, id) {
		t.Fatal("source receipt changed", progress, found, err)
	}
}

func TestSourcePageReclaimResumesBoundedScanAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe4)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var ids []string
	for i := 0; i < 9; i++ {
		text := fmt.Sprintf("Atlas live scan note %02d uses Go.", i)
		doc, err := s.CreateNoteDocument(ctx, text, at.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, doc.SourceID)
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("reclaim-resume"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		record.Sources = nil
		record.SourcePageCount = 18
		record.SourceCount = len(ids) + 8*63
		for i := 0; i < 18; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{}}
			if i < 8 {
				page.Sources = []string{ids[i]}
				for j := 0; j < 63; j++ {
					page.Sources = append(page.Sources, fmt.Sprintf("%064x", 10000+i*100+j))
				}
				slices.Sort(page.Sources)
			}
			if i == 17 {
				page.Sources = []string{ids[8]}
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, incomplete, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || changed || !incomplete {
		t.Fatalf("first scan was not bounded: %t %t %v", changed, incomplete, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.ReclaimSourcePage != 8 {
			return fmt.Errorf("scan position not saved: %+v %t %v", record, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err = s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !changed {
		t.Fatalf("scan did not resume at empty page: %t %v", changed, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 17 {
			return fmt.Errorf("page not reclaimed: %+v %t %v", record, found, err)
		}
		page, err := s.readInferredSourcePage(r, id, 8)
		if err != nil || len(page.Sources) != 1 || page.Sources[0] != ids[8] {
			return fmt.Errorf("tail move lost live source: %+v %v", page, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSparseNonemptySourcePagesCanBeReclaimed(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe5), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var ids []string
	for i := 0; i < 9; i++ {
		text := fmt.Sprintf("Atlas current sparse note %02d uses Go.", i)
		doc, err := s.CreateNoteDocument(ctx, text, at.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, doc.SourceID)
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("sparse-nonempty"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		record.Sources = nil
		record.SourcePageCount = 9
		for i, source := range ids {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{source}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !changed {
		t.Fatalf("sparse live source pages were not packed: %t %v", changed, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 8 || record.SourceCount != len(ids) {
			return fmt.Errorf("record after packing: %+v %t %v", record, found, err)
		}
		var got []string
		for i := 0; i < record.SourcePageCount; i++ {
			page, err := s.readInferredSourcePage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Sources...)
		}
		slices.Sort(got)
		want := slices.Clone(ids)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("source links changed: got %v want %v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, source := range ids {
		progress, found, err := s.GetEnrichmentProgress(ctx, source)
		if err != nil || !found || !slices.Contains(progress.Entities, id) {
			t.Fatal("reverse receipt changed", source, progress, found, err)
		}
	}
}

func TestSourcePageReclaimDoesNotCombineLegacyDuplicateLinks(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe6), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	text := "Atlas uses Go."
	doc, err := s.CreateNoteDocument(ctx, text, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("duplicate-source-pages"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		record.Sources = nil
		record.SourcePageCount = 9
		record.SourceCount = 2 + 7*inferredSourcePageSize
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{doc.SourceID}}
			if i > 0 && i < 8 {
				page.Sources = nil
				for j := 0; j < inferredSourcePageSize; j++ {
					page.Sources = append(page.Sources, fmt.Sprintf("%064x", 1000+i*100+j))
				}
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || changed {
		t.Fatalf("ambiguous duplicate sources were combined: %t %v", changed, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 9 || record.SourceCount != 2+7*inferredSourcePageSize {
			return fmt.Errorf("record changed: %+v %t %v", record, found, err)
		}
		for _, i := range []int{0, 8} {
			page, err := s.readInferredSourcePage(r, id, i)
			if err != nil || len(page.Sources) != 1 || page.Sources[0] != doc.SourceID {
				return fmt.Errorf("legacy link changed: %+v %v", page, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, doc.SourceID)
	if err != nil || !found || !slices.Contains(progress.Entities, id) {
		t.Fatal("reverse receipt changed", progress, found, err)
	}
}

func TestFullTailMovesInBoundedStepsToReclaimPage(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe7)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var ids []string
	for i := 0; i < 9; i++ {
		text := fmt.Sprintf("Atlas full tail note %02d uses Go.", i)
		doc, err := s.CreateNoteDocument(ctx, text, at.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, doc.SourceID)
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("reclaim-full-tail"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	allIDs := slices.Clone(ids)
	for i := 0; i < 63; i++ {
		allIDs = append(allIDs, fmt.Sprintf("%064x", 2000+i))
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		record.Sources = nil
		record.SourcePageCount = 9
		record.SourceCount = len(allIDs)
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{ids[i]}}
			if i == 8 {
				page.Sources = append(page.Sources, allIDs[len(ids):]...)
				slices.Sort(page.Sources)
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 2; step++ {
		_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
		if err != nil || !changed {
			t.Fatalf("full tail did not advance at step %d: %t %v", step, changed, err)
		}
		if step == 0 {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 8 || record.SourceCount != len(allIDs) {
			return fmt.Errorf("full tail not reclaimed: %+v %t %v", record, found, err)
		}
		var got []string
		for i := 0; i < record.SourcePageCount; i++ {
			page, err := s.readInferredSourcePage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Sources...)
		}
		slices.Sort(got)
		want := slices.Clone(allIDs)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("source links changed: got %v want %v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, source := range ids {
		progress, found, err := s.GetEnrichmentProgress(ctx, source)
		if err != nil || !found || !slices.Contains(progress.Entities, id) {
			t.Fatal("reverse receipt changed", source, progress, found, err)
		}
	}
}

func TestPartialSourcePageMovePreservesDuplicateMultiplicity(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe8), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	var ids []string
	for i := 0; i < 2; i++ {
		text := fmt.Sprintf("Atlas duplicate case %d uses Go.", i)
		doc, err := s.CreateNoteDocument(ctx, text, at.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, doc.SourceID)
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("partial-duplicate"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil || !found {
			return fmt.Errorf("missing record: %t %v", found, err)
		}
		record.Sources, record.SourcePageCount, record.SourceCount = nil, 9, 3+7*inferredSourcePageSize
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{ids[0]}}
			if i > 0 && i < 8 {
				page.Sources = nil
				for j := 0; j < inferredSourcePageSize; j++ {
					page.Sources = append(page.Sources, fmt.Sprintf("%064x", 3000+i*100+j))
				}
			}
			if i == 8 {
				page.Sources = slices.Clone(ids)
				slices.Sort(page.Sources)
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err := s.ResumeNoteClaimRetirement(ctx)
	if err != nil || !changed {
		t.Fatalf("distinct source did not move: %t %v", changed, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, found, err := s.readInferredRecord(r, id)
		if err != nil || !found || record.SourcePageCount != 9 || record.SourceCount != 3+7*inferredSourcePageSize {
			return fmt.Errorf("record changed: %+v %t %v", record, found, err)
		}
		first, err := s.readInferredSourcePage(r, id, 0)
		if err != nil || len(first.Sources) != 2 || !slices.Contains(first.Sources, ids[0]) || !slices.Contains(first.Sources, ids[1]) {
			return fmt.Errorf("first page lost links: %+v %v", first, err)
		}
		tail, err := s.readInferredSourcePage(r, id, 8)
		if err != nil || len(tail.Sources) != 1 || tail.Sources[0] != ids[0] {
			return fmt.Errorf("duplicate was lost: %+v %v", tail, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err = s.ResumeNoteClaimRetirement(ctx)
	if err != nil || changed {
		t.Fatalf("duplicate was merged into the same page: %t %v", changed, err)
	}
	for _, source := range ids {
		progress, found, err := s.GetEnrichmentProgress(ctx, source)
		if err != nil || !found || !slices.Contains(progress.Entities, id) {
			t.Fatal("reverse receipt changed", source, progress, found, err)
		}
	}
}

func TestSparseLargeSourceDirectoryKeepsInitialCurrentFact(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe7), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	doc, err := s.CreateNoteDocument(ctx, "Old note", at)
	if err != nil {
		t.Fatal(err)
	}
	old := doc.SourceID
	if _, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, "New note", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	fact := knowledge.Fact{ID: "current", Text: "A current authored fact", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	err = s.inferredUpdate(ctx, func(tx *Tx) error {
		if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, 0), mustJSON(inferredFactPage{EntityID: id, Index: 0, Facts: []knowledge.Fact{fact}})); err != nil {
			return err
		}
		for i := 0; i < 129; i++ {
			page := inferredSourcePage{EntityID: id, Index: i, Sources: []string{old}}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, FactPageCount: 1, FactCount: 1, SourcePageCount: 129, SourceCount: 129}, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 || entity.Facts[0].ID != fact.ID || entity.FactsHasMore {
		t.Fatalf("sparse directory hid the initial fact: %+v %t %v", entity, found, err)
	}
	page, err := s.ListInferredKnowledge(ctx, enrich.PageRequest{Limit: 10})
	if err != nil || len(page.Entities) != 1 || len(page.Entities[0].Facts) != 1 || page.Entities[0].Facts[0].ID != fact.ID {
		t.Fatalf("sparse directory list: %+v %v", page, err)
	}
}
