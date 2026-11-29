package client

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/search"
)

func TestAskPreservesCompleteAuthoredLibraryFact(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	ctx := context.Background()
	note := strings.Repeat("Project context. ", 100) + "Rollback owner is Mira."
	if _, err := c.AddKnowledge(ctx, knowledge.Project, "Atlas", note); err != nil {
		t.Fatal(err)
	}

	got, err := c.AskMemory(ctx, "What do you remember about Atlas?")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 1 || !strings.Contains(got.Sources[0].Text, note) {
		t.Fatalf("authored fact disappeared from inspectable evidence: sources=%+v", got.Sources)
	}
	if !strings.Contains(got.Answer.Text, "Rollback owner is Mira.") && !got.CoverageLimited {
		t.Fatalf("fact tail missing from answer without excerpt coverage: answer=%q limited=%v", got.Answer.Text, got.CoverageLimited)
	}
}

func TestAskReportsIncompleteInferredSubjectFacts(t *testing.T) {
	c, store, at := todayTaskClient(t)
	ctx := context.Background()
	for i := 0; i <= knowledge.MaxFacts; i++ {
		text := fmt.Sprintf("Atlas has saved detail %03d.", i)
		source, err := capture.SanitizeObservation("editor.app", "work.example", text, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutObservationAt(ctx, source, at); err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("recall-window"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: source.ContentID()}}}
		if err := store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	for _, question := range []string{"What do you remember about Atlas?", "What is still open for Atlas?"} {
		plan, err := assistant.PlanQuestion(question, at, nil)
		if err != nil {
			t.Fatal(err)
		}
		retrieval, err := c.RetrievePlan(ctx, plan)
		if err != nil || !retrieval.Diagnosis.LibraryRecallLimited {
			t.Fatalf("%q lost bounded Library coverage: diagnosis=%+v err=%v", question, retrieval.Diagnosis, err)
		}
		answer, err := c.AskMemory(ctx, question)
		if err != nil || !answer.CoverageLimited {
			t.Fatalf("%q presented incomplete evidence as complete: coverage=%t err=%v", question, answer.CoverageLimited, err)
		}
	}
}

func TestLibraryFactsUseAvailableContextBeforeExcerpting(t *testing.T) {
	c := NewClient(&testData{})
	defer c.Close()
	fact := strings.Repeat("Project context. ", 100) + "Rollback owner is Mira."
	for _, authored := range []bool{false, true} {
		t.Run(fmt.Sprintf("authored_%v", authored), func(t *testing.T) {
			source := knowledge.Source{UserAuthored: authored}
			if !authored {
				source.ID = strings.Repeat("a", 64)
			}
			entity := knowledge.Entity{ID: "atlas", Name: "Atlas", Kind: knowledge.Project, State: knowledge.Confirmed, Facts: []knowledge.Fact{{
				ID: "fact", Text: fact, State: knowledge.Confirmed, Sources: []knowledge.Source{source},
			}}}
			evidence, err := c.inferredEntitiesEvidence(context.Background(), assistant.Plan{}, []knowledge.Entity{entity}, false)
			if err != nil {
				t.Fatal(err)
			}
			packed, err := assistant.PackContext("What do you remember about Atlas?", evidence)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(packed.User, "Rollback owner is Mira.") || packed.Truncated != 0 {
				t.Fatalf("available context lost Library fact tail: truncated=%d context=%s", packed.Truncated, packed.User)
			}
		})
	}
}

func TestAskPreservesLargeStoredLibraryEntity(t *testing.T) {
	c, store, _ := todayTaskClient(t)
	ctx := context.Background()
	entity := knowledge.Entity{ID: "atlas", Name: "Atlas", Kind: knowledge.Project, State: knowledge.Confirmed}
	for i := 0; i < knowledge.MaxFacts; i++ {
		fact := fmt.Sprintf("Fact %03d: ", i) + strings.Repeat("a", 3880) + fmt.Sprintf(" tail %03d", i)
		loop := fmt.Sprintf("Loop %03d: ", i) + strings.Repeat("b", 3880) + fmt.Sprintf(" tail %03d", i)
		entity.Facts = append(entity.Facts, knowledge.Fact{ID: fmt.Sprintf("fact-%03d", i), Text: fact, State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}})
		entity.OpenLoops = append(entity.OpenLoops, knowledge.OpenLoop{ID: fmt.Sprintf("loop-%03d", i), Text: loop, State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}})
	}
	if err := store.PutKnowledgeEntity(ctx, entity); err != nil {
		t.Fatal(err)
	}
	got, err := c.AskMemory(ctx, "What do you remember about Atlas?")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 1 || !got.CoverageLimited || got.Truncated == 0 {
		t.Fatalf("large entity failed normal excerpt coverage: sources=%d limited=%v truncated=%d", len(got.Sources), got.CoverageLimited, got.Truncated)
	}
	for i := range entity.Facts {
		if !strings.Contains(got.Sources[0].Text, entity.Facts[i].Text) || !strings.Contains(got.Sources[0].Text, entity.OpenLoops[i].Text) {
			t.Fatalf("inspectable evidence lost fact or open loop %d", i)
		}
	}
}

func TestLiteralAskReportsExcludedExactMatches(t *testing.T) {
	for _, matchCount := range []int{8, 9} {
		t.Run(fmt.Sprintf("%d_matches", matchCount), func(t *testing.T) {
			now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
			d := &testData{
				observations:  map[string]capture.SanitizedObservation{},
				observationAt: map[string]time.Time{},
			}
			for i := 0; i < matchCount; i++ {
				o, err := capture.SanitizeObservation("editor.app", "", fmt.Sprintf("launch_ready evidence %d", i), 4096)
				if err != nil {
					t.Fatal(err)
				}
				d.observations[o.ContentID()] = o
				d.observationAt[o.ContentID()] = now
				d.page.Hits = append(d.page.Hits, search.IndexHit{SourceID: o.ContentID(), Bytes: len(o.Text()) + len(o.AppID()), MatchedTerms: 1})
			}
			c := NewClient(d)
			defer c.Close()
			c.askNow = func() time.Time { return now }

			got, err := c.AskMemory(context.Background(), "Find launch_ready")
			if err != nil {
				t.Fatal(err)
			}
			if !got.Plan.Literal || len(got.Sources) != 8 {
				t.Fatalf("unexpected exact lookup: literal=%v sources=%d", got.Plan.Literal, len(got.Sources))
			}
			if want := matchCount > 8; got.CoverageLimited != want {
				t.Fatalf("excluded exact matches misreported: matches=%d sources=%d limited=%v want=%v", matchCount, len(got.Sources), got.CoverageLimited, want)
			}
		})
	}
}

func TestAskFindsCurrentNoteAfterManyRevisions(t *testing.T) {
	c, store, at := todayTaskClient(t)
	ctx := context.Background()
	var doc notes.Document
	const revisions = knowledge.MaxFacts + 172
	for revision := 1; revision <= revisions; revision++ {
		text := fmt.Sprintf("Atlas revision %03d uses Go.", revision)
		var err error
		if revision == 1 {
			doc, err = store.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = store.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(revision)*time.Minute))
		}
		if err != nil {
			t.Fatalf("revision %d: %v", revision, err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("revision-recall"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatalf("revision %d enrichment: %v", revision, err)
		}
	}
	c.askNow = func() time.Time { return at.Add((revisions + 1) * time.Minute) }
	plan, planErr := assistant.PlanQuestion("What do you remember about Atlas?", c.askNow(), nil)
	if planErr != nil {
		t.Fatal(planErr)
	}
	retrieval, retrievalErr := c.RetrievePlan(ctx, plan)
	if retrievalErr != nil {
		t.Fatalf("retrieval for plan %+v: %v", plan, retrievalErr)
	}
	if len(retrieval.Evidence) == 0 {
		t.Fatalf("no evidence for plan %+v", plan)
	}
	result, err := c.AskMemory(ctx, "What do you remember about Atlas?")
	if err != nil {
		t.Fatal(err)
	}
	current := fmt.Sprintf("Atlas revision %03d uses Go.", revisions)
	found := false
	for _, source := range result.Sources {
		if strings.Contains(source.Text, current) {
			found = true
		}
		if strings.Contains(source.Text, "Atlas revision 001 uses Go.") {
			t.Fatal("obsolete note fact appeared as current evidence")
		}
	}
	if !found {
		t.Fatalf("current note was not returned as evidence: answer=%q sources=%d limited=%t", result.Answer.Text, len(result.Sources), result.CoverageLimited)
	}
}
