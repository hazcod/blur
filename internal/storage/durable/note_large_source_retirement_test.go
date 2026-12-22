package durable

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestFullSourceDirectoryRetiresOnlyUnprotectedObsoleteNote(t *testing.T) {
	for _, mode := range []string{"eligible", "offset", "duplicate", "confirmed", "deterministic", "dismissed", "shared", "suppressed", "future", "superseded", "correcting"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf1), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
			old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
			if err != nil {
				t.Fatal(err)
			}
			apply := func(source, text string) {
				t.Helper()
				err := s.applyEnrichmentAfterReset(ctx, enrich.Chunk{SourceID: source, ModelKey: enrich.ModelKey("large-source"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: source}}}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			apply(old.SourceID, "Atlas old evidence.")
			current, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas current evidence.", at.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			apply(current.SourceID, "Atlas current evidence.")
			id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
			if err := s.inferredUpdate(ctx, func(tx *Tx) error {
				record, found, err := s.readInferredRecord(tx.writer, id)
				if err != nil || !found {
					return fmt.Errorf("missing subject: %v", err)
				}
				for i := 0; i < 9; i++ {
					page := inferredSourcePage{EntityID: id, Index: i}
					for j := 0; j < inferredSourcePageSize; j++ {
						page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
					}
					if mode == "duplicate" && i == 0 {
						page.Sources[0] = old.SourceID
						sort.Strings(page.Sources)
					}
					if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
						return err
					}
				}
				record.SourcePageCount = 9
				record.SourceCount += 9 * inferredSourcePageSize
				if mode == "offset" {
					record.RetireSourceOffset = 320
				}
				if mode == "suppressed" {
					progress, _, err := s.readEnrichmentProgress(tx.writer, old.SourceID)
					if err != nil {
						return err
					}
					progress.Suppressed = true
					if err := tx.putEnrichmentProgress(progress); err != nil {
						return err
					}
				}
				if mode == "future" {
					if err := tx.putIndexValueLocked(noteDocumentSourceNS, old.SourceID, mustJSON(noteDocumentSource{ID: old.ID, Revision: current.Revision + 1})); err != nil {
						return err
					}
				}
				if mode == "confirmed" || mode == "deterministic" || mode == "dismissed" || mode == "shared" || mode == "superseded" || mode == "correcting" {
					for i := 0; i < record.FactPageCount; i++ {
						page, err := s.readInferredFactPage(tx.writer, id, i)
						if err != nil {
							return err
						}
						for j := range page.Facts {
							if mode == "confirmed" && slices.ContainsFunc(page.Facts[j].Sources, func(src knowledge.Source) bool { return src.ID == old.SourceID }) {
								page.Facts[j].State = knowledge.Confirmed
							}
							if (mode == "deterministic" || mode == "dismissed") && slices.ContainsFunc(page.Facts[j].Sources, func(src knowledge.Source) bool { return src.ID == old.SourceID }) {
								page.Facts[j].State = knowledge.State(mode)
							}
							if mode == "shared" && slices.ContainsFunc(page.Facts[j].Sources, func(src knowledge.Source) bool { return src.ID == old.SourceID }) {
								page.Facts[j].Sources = append(page.Facts[j].Sources, knowledge.Source{ID: current.SourceID})
							}
							if mode == "superseded" && slices.ContainsFunc(page.Facts[j].Sources, func(src knowledge.Source) bool { return src.ID == current.SourceID }) {
								page.Facts[j].Supersedes = []string{old.SourceID}
							}
							if mode == "correcting" && slices.ContainsFunc(page.Facts[j].Sources, func(src knowledge.Source) bool { return src.ID == old.SourceID }) {
								page.Facts[j].Supersedes = []string{fmt.Sprintf("%064x", 999999)}
							}
						}
						if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
							return err
						}
					}
				}
				return tx.putInferredRecord(record, true)
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "offset" {
				if changed, err := s.retireNoteEntity(ctx, id, true); err != nil || !changed {
					t.Fatal("source cursor skipped the earlier candidate", changed, err)
				}
			} else {
				for step := 0; step < 20; step++ {
					changed, _, done, err := s.retireSupersededNoteEntityClaims(ctx, id, true)
					if err != nil {
						t.Fatal(err)
					}
					if changed || done {
						break
					}
				}
			}
			progress, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
			if err != nil || !found {
				t.Fatal(progress, found, err)
			}
			has := slices.Contains(progress.Entities, id)
			if (mode == "eligible" || mode == "offset") && has {
				t.Fatal("full source directory blocked obsolete source retirement")
			}
			if mode != "eligible" && mode != "offset" && !has {
				t.Fatal("protected source receipt removed", mode)
			}
			if err := s.view(ctx, func(r bolt.Reader) error {
				record, _, err := s.readInferredRecord(r, id)
				if err != nil {
					return err
				}
				if mode == "eligible" && slices.Contains(record.Sources, old.SourceID) {
					return fmt.Errorf("obsolete inline link remains")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "eligible" {
				if err := s.DeleteNoteDocument(ctx, current.ID, current.Revision); err != nil {
					t.Fatal("whole-note erasure after source retirement:", err)
				}
				for _, source := range []string{old.SourceID, current.SourceID} {
					if _, found, err := s.GetEnrichmentProgress(ctx, source); err != nil || found {
						t.Fatal("erasure left a source receipt", source, found, err)
					}
				}
			}
		})
	}
}

func TestFullSourceRetirementReportsUnfinishedPacking(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf2), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			for j := 0; j < inferredSourcePageSize; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", j+1))
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, SourcePageCount: 9, SourceCount: 9 * inferredSourcePageSize}, false)
	}); err != nil {
		t.Fatal(err)
	}
	changed, _, done, err := s.retireSupersededNoteEntityClaims(ctx, id, false)
	if err != nil || changed || done {
		t.Fatalf("packing still has pages to scan: changed=%t done=%t err=%v", changed, done, err)
	}
}

func TestLargeSourceRetirementFitsTransactionAtPhysicalLimits(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf3), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	old, err := s.CreateNoteDocument(ctx, "Atlas old evidence.", at)
	if err != nil {
		t.Fatal(err)
	}
	chunk := enrich.Chunk{SourceID: old.SourceID, ModelKey: enrich.ModelKey("large-source-budget"), End: 19, Next: 19, Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas old evidence.", SourceID: old.SourceID}}}
	if err := s.applyEnrichmentAfterReset(ctx, chunk, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateNoteDocument(ctx, old.ID, old.Revision, "Atlas newer evidence.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		for i := 0; i < maxLargeRetirementSourcePages; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			for j := 0; j < inferredSourcePageSize; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		var supersedes []string
		for i := 1; i <= 26; i++ {
			supersedes = append(supersedes, fmt.Sprintf("%064x", i))
		}
		for i := 0; i < maxRetirementFactPages; i++ {
			page := inferredFactPage{EntityID: id, Index: i}
			for j := 0; j < inferredFactPageSize; j++ {
				fact := knowledge.Fact{ID: fmt.Sprintf("fact-%d-%d", i, j), Text: strings.Repeat("x", knowledge.MaxTextBytes), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: supersedes}
				if j == 0 {
					fact.State = knowledge.Proposed
					fact.Sources = []knowledge.Source{{ID: old.SourceID}}
					fact.Supersedes = nil
				}
				page.Facts = append(page.Facts, fact)
			}
			encoded := mustJSON(page)
			if len(encoded) > inferredFactPageBytes || len(encoded) < inferredFactPageBytes-6000 {
				return fmt.Errorf("fact page not near limit: %d", len(encoded))
			}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), encoded); err != nil {
				return err
			}
		}
		record.FactPagesVersion = 1
		record.Entity.Facts = nil
		record.FactPageCount = maxRetirementFactPages
		record.FactCount = maxRetirementFactPages * inferredFactPageSize
		record.SourcePageCount = maxLargeRetirementSourcePages
		record.SourceCount += maxLargeRetirementSourcePages * inferredSourcePageSize
		return tx.putInferredRecord(record, true)
	}); err != nil {
		t.Fatal(err)
	}
	changed := false
	for step := 0; step < 20; step++ {
		changed, _, _, err = s.retireSupersededNoteEntityClaims(ctx, id, true)
		if err != nil || changed {
			break
		}
	}
	if err != nil || !changed {
		t.Fatal("bounded large-directory retirement failed", changed, err)
	}
	progress, found, err := s.GetEnrichmentProgress(ctx, old.SourceID)
	if err != nil || !found || slices.Contains(progress.Entities, id) {
		t.Fatal("receipt was not retired", progress, found, err)
	}
}

func TestSourcePackingKeepsRetirementProgress(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf4), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		count := 0
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			n := inferredSourcePageSize
			if i == 0 {
				n--
			}
			for j := 0; j < n; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
			}
			count += n
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, SourcePageCount: 9, SourceCount: count, RetireSourceOffset: 450}, false)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		changed, _, _, err := tx.reclaimSparseInferredSourcePage(record)
		if err != nil {
			return err
		}
		if !changed {
			return fmt.Errorf("fixture did not move a link")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, _, err := s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		if record.RetireSourceOffset != 450 {
			return fmt.Errorf("retirement cursor reset to %d", record.RetireSourceOffset)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLargeSourceIndependentScansCompleteOutOfPhase(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xf5)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < maxLargeRetirementSourcePages; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			for j := 0; j < inferredSourcePageSize; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		return tx.putInferredRecord(inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, SourcePageCount: maxLargeRetirementSourcePages, SourceCount: maxLargeRetirementSourcePages * inferredSourcePageSize, RetireSourceOffset: 128}, false)
	}); err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 90; step++ {
		changed, _, done, err := s.retireSupersededNoteEntityClaims(ctx, id, false)
		if err != nil || changed {
			t.Fatal(step, changed, err)
		}
		if done {
			return
		}
		if step == 5 || step == 18 {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatal("independent scans never completed")
}

func TestLargeSourcePhaseDoesNotMigrateLegacyFactsTwice(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf6), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	makeFact := func(id string) knowledge.Fact {
		return knowledge.Fact{ID: id, Text: id, State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	}
	want := []knowledge.Fact{makeFact("inline"), makeFact("overflow-1"), makeFact("overflow-2")}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			for j := 0; j < inferredSourcePageSize; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, SourcePageCount: 9, SourceCount: 9 * inferredSourcePageSize}
		if err := tx.putInferredRecord(record, false); err != nil {
			return err
		}
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		for i := 0; i < 2; i++ {
			page := inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{want[i+1]}}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record.FactPagesVersion = 0
		record.Entity.Facts = []knowledge.Fact{want[0]}
		record.FactPageCount = 2
		record.FactCount = 3
		return tx.putIndexValueLocked(inferredEntityNS, id, mustJSON(record))
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, _, err := s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		got := slices.Clone(record.Entity.Facts)
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Facts...)
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("legacy facts changed: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLargeSourcePhaseDefersAfterLegacyMigrationExceedsFactLimit(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xf7), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	makeFact := func(i int) knowledge.Fact {
		return knowledge.Fact{ID: fmt.Sprintf("fact-%d", i), Text: fmt.Sprintf("fact %d", i), State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	}
	if err := s.inferredUpdate(ctx, func(tx *Tx) error {
		for i := 0; i < 9; i++ {
			page := inferredSourcePage{EntityID: id, Index: i}
			for j := 0; j < inferredSourcePageSize; j++ {
				page.Sources = append(page.Sources, fmt.Sprintf("%064x", i*inferredSourcePageSize+j+1))
			}
			if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record := inferredRecord{Entity: knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed}, FactPagesVersion: 1, SourcePageCount: 9, SourceCount: 9 * inferredSourcePageSize}
		if err := tx.putInferredRecord(record, false); err != nil {
			return err
		}
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		for i := 0; i < maxRetirementFactPages; i++ {
			page := inferredFactPage{EntityID: id, Index: i, Facts: []knowledge.Fact{makeFact(i + 1)}}
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, i), mustJSON(page)); err != nil {
				return err
			}
		}
		record.FactPagesVersion = 0
		record.Entity.Facts = []knowledge.Fact{makeFact(0)}
		record.FactPageCount = maxRetirementFactPages
		record.FactCount = maxRetirementFactPages + 1
		return tx.putIndexValueLocked(inferredEntityNS, id, mustJSON(record))
	}); err != nil {
		t.Fatal(err)
	}
	changed, _, done, err := s.retireSupersededNoteEntityClaims(ctx, id, false)
	if err != nil || changed || done {
		t.Fatal("migration did not defer", changed, done, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		record, _, err := s.readInferredRecord(r, id)
		if err != nil {
			return err
		}
		if record.FactPageCount != maxRetirementFactPages+1 || record.LargeSourcePhase != 1 {
			return fmt.Errorf("unexpected migrated state: %+v", record)
		}
		var got []knowledge.Fact
		for i := 0; i < record.FactPageCount; i++ {
			page, err := s.readInferredFactPage(r, id, i)
			if err != nil {
				return err
			}
			got = append(got, page.Facts...)
		}
		for i, f := range got {
			if !reflect.DeepEqual(f, makeFact(i)) {
				return fmt.Errorf("fact %d changed: %+v", i, f)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.retireSupersededNoteEntityClaims(ctx, id, false); err != nil {
		t.Fatal("oversized maintenance did not resume", err)
	}
}
