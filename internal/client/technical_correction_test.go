package client

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

func TestTechnicalCurrentQuestionHonorsCorrectionAndKeepsOriginalSearchable(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns agent_build_01.", now)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns agent_build_01."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return now.Add(time.Hour) }
	got, err := c.AskMemory(ctx, "Who owns agent_build_01?")
	if err != nil || got.Answer.InsufficientEvidence || !strings.Contains(got.Answer.Text, "Alex owns agent_build_01.") || strings.Contains(got.Answer.Text, "Mira owns agent_build_01.") || !slices.ContainsFunc(got.Sources, func(e assistant.Evidence) bool {
		return e.Origin == assistant.OriginUserCorrection && strings.Contains(e.Text, "Alex owns agent_build_01.")
	}) || slices.ContainsFunc(got.Sources, func(e assistant.Evidence) bool { return e.SourceID == old }) {
		t.Fatalf("technical current answer ignored saved correction: %+v err=%v", got, err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, "Who owns agent_build_01?", got))
	followup, err := c.AskMemoryWithHistory(ctx, "Make it shorter", history)
	if err != nil || followup.Answer.InsufficientEvidence || !strings.Contains(followup.Answer.Text, "Alex owns agent_build_01.") || slices.ContainsFunc(followup.Sources, func(e assistant.Evidence) bool { return e.SourceID == old }) {
		t.Fatalf("technical correction did not survive its follow-up: %+v err=%v", followup, err)
	}
	original, err := c.AskMemoryWithHistory(ctx, "Show the original source", history)
	if err != nil || !slices.ContainsFunc(original.Sources, func(e assistant.Evidence) bool { return e.SourceID == old }) {
		t.Fatalf("technical correction did not retain its original citation: %+v err=%v", original, err)
	}
	page, err := store.SearchExact(ctx, search.ExactQuery{Terms: []string{"01", "agent", "build"}, TopK: 3, MaxRows: 48, MaxBytes: search.MaxIndexBytes})
	if err != nil || !slices.ContainsFunc(page.Hits, func(hit search.IndexHit) bool { return hit.SourceID == old }) {
		t.Fatalf("correction removed searchable original: %+v err=%v", page, err)
	}
	historical, err := c.AskMemory(ctx, "What did I read about agent_build_01?")
	if err != nil || !slices.ContainsFunc(historical.Sources, func(e assistant.Evidence) bool { return e.SourceID == old }) {
		t.Fatalf("historical question lost its original: %+v err=%v", historical, err)
	}
}

func TestTechnicalCorrectionFindsLaterSubjectLinkedToSameSource(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	var lines []string
	var proposals []derive.Proposal
	for i := 0; i < 8; i++ {
		name := fmt.Sprintf("Person%02d", i)
		fact := fmt.Sprintf("%s owns agent_build_01.", name)
		lines = append(lines, fact)
		proposals = append(proposals, derive.Proposal{Kind: knowledge.Person, Name: name, Fact: fact})
	}
	var body strings.Builder
	for start := 0; start < len(lines); start += 3 {
		body.WriteString(strings.Join(lines[start:min(start+3, len(lines))], "\n"))
		body.WriteString("\n")
		body.WriteString(strings.Repeat("context ", 115))
		body.WriteString("\n")
	}
	text := body.String()
	source, err := capture.SanitizeObservation("editor.app", "work.example", text, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, source, now); err != nil {
		t.Fatal(err)
	}
	for i := range proposals {
		proposals[i].SourceID = source.ContentID()
	}
	submitted := make(map[string]bool)
	for start := 0; ; {
		end, next, complete, err := enrich.NextSizedChunk(source.Text(), start, enrich.ChunkBytes)
		if err != nil {
			t.Fatal(err)
		}
		var selected []derive.Proposal
		for _, proposal := range proposals {
			if !submitted[proposal.Name] && strings.Contains(source.Text()[start:end], proposal.Fact) {
				selected = append(selected, proposal)
				submitted[proposal.Name] = true
			}
		}
		chunk := enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("technical-shared-source"), Start: start, End: end, Next: next, Complete: complete, Proposals: selected}
		if err := store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
		if complete {
			break
		}
		start = next
	}
	if len(submitted) != len(proposals) {
		t.Fatalf("fixture omitted proposals: %d of %d", len(submitted), len(proposals))
	}
	progress, found, err := store.GetEnrichmentProgress(ctx, source.ContentID())
	if err != nil || !found || len(progress.Entities) != 8 {
		t.Fatalf("fixture missing subject links: %+v found=%t err=%v", progress, found, err)
	}
	id := progress.Entities[len(progress.Entities)-1]
	entity, found, err := store.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 {
		t.Fatal(entity, found, err)
	}
	if err := store.CorrectInferredFact(ctx, id, entity.Facts[0].ID, "Alex owns agent_build_01."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	got, err := c.AskMemory(ctx, "Who owns agent_build_01?")
	if err != nil || got.Answer.InsufficientEvidence || !strings.Contains(got.Answer.Text, "Alex owns agent_build_01.") || slices.ContainsFunc(got.Sources, func(e assistant.Evidence) bool { return e.SourceID == source.ContentID() }) {
		t.Fatalf("later linked correction was missed: %+v err=%v", got, err)
	}
}

func TestTechnicalCorrectionWithoutExactIdentifierDoesNotReviveOriginal(t *testing.T) {
	for _, correction := range []string{"Alex owns it.", "Alex owns agent_build_02."} {
		t.Run(correction, func(t *testing.T) {
			ctx := context.Background()
			_, store, now := todayTaskClient(t)
			old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns agent_build_01.", now)
			if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, correction); err != nil {
				t.Fatal(err)
			}
			c := NewClient(store)
			defer c.Close()
			got, err := c.AskMemory(ctx, "Who owns agent_build_01?")
			if err != nil || !got.Answer.InsufficientEvidence || !got.CoverageLimited || len(got.Sources) != 0 || strings.Contains(got.Answer.Text, "Mira owns") || slices.ContainsFunc(got.Sources, func(e assistant.Evidence) bool { return e.SourceID == old }) {
				t.Fatalf("uncertain correction revived a stale technical claim: %+v err=%v", got, err)
			}
		})
	}
}

func TestTechnicalCorrectionKeepsAdditionalRequiredTerms(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	_, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns agent_build_01 canaryflag.", now)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns agent_build_01 staging."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns agent_build_01 canaryflag?", Terms: []string{"01", "agent", "build", "canaryflag"}, TechnicalSubjects: []string{"agent_build_01"}, Literal: true, MatchOnly: true}
	got, err := c.RetrievePlan(ctx, plan)
	if err != nil || len(got.Evidence) != 0 || !got.Diagnosis.LibraryRecallLimited {
		t.Fatalf("correction without required canaryflag became evidence: %+v err=%v", got, err)
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns agent_build_01 canaryflag."); err != nil {
		t.Fatal(err)
	}
	got, err = c.RetrievePlan(ctx, plan)
	if err != nil || len(got.Evidence) != 1 || !strings.Contains(got.Evidence[0].Text, "Alex owns agent_build_01 canaryflag.") {
		t.Fatalf("matching correction lost its required terms: %+v err=%v", got, err)
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns agentbuild01 canaryflag."); err != nil {
		t.Fatal(err)
	}
	got, err = c.RetrievePlan(ctx, plan)
	if err != nil || len(got.Evidence) != 1 || !strings.Contains(got.Evidence[0].Text, "Alex owns agentbuild01 canaryflag.") {
		t.Fatalf("separator variation lost a matching correction: %+v err=%v", got, err)
	}
}

func TestTechnicalComparisonMergesSubjectCoverageForSharedCorrection(t *testing.T) {
	ctx := context.Background()
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	entityID := "auto-" + strings.Repeat("c", 64)
	subjects := []string{"agent_build_01", "agent_build_02"}
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "What did agent_build_01 and agent_build_02 each finish?", Terms: []string{"01", "02", "agent", "build"}, TechnicalSubjects: subjects, TechnicalComparison: true}
	authority := newTopicAuthority(nil, nil)
	authority.checked[first] = topicReceipt{found: true, entities: []string{entityID}}
	authority.checked[second] = topicReceipt{found: true, entities: []string{entityID}}
	authority.projected[entityID] = knowledge.Entity{ID: entityID, Kind: knowledge.Person, Name: "Mira", State: knowledge.Confirmed, Facts: []knowledge.Fact{{ID: "shared", Text: "agent_build_01 and agent_build_02 finished the parser.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: []string{first, second}}}}
	originals := []assistant.Evidence{{SourceID: first, TechnicalSubjects: subjects[:1]}, {SourceID: second, TechnicalSubjects: subjects[1:]}}
	got, limited, err := (&Client{}).technicalCorrectionEvidence(ctx, plan, authority, originals, nil)
	if err != nil || limited || len(got) != 1 || !slices.Equal(got[0].TechnicalSubjects, subjects) {
		t.Fatalf("shared correction lost independently supported subjects: %+v limited=%t err=%v", got, limited, err)
	}
}

func TestTechnicalComparisonKeepsTenEnrichedSubjectsWithCorrection(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	var subjects, originals []string
	for i := 1; i <= 10; i++ {
		subject := fmt.Sprintf("agent_build_%02d", i)
		name := fmt.Sprintf("Person%02d", i)
		text := fmt.Sprintf("%s finished verified change %02d.", subject, i)
		old, entity := directEntityCorrectionSource(t, store, name, "editor.app", "work.example", text, now)
		if i == 3 {
			if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "agent_build_03 finished the corrected parser."); err != nil {
				t.Fatal(err)
			}
		}
		subjects, originals = append(subjects, subject), append(originals, old)
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return now.Add(time.Hour) }
	got, err := c.AskMemory(ctx, "What did "+strings.Join(subjects, " and ")+" each finish?")
	if err != nil || got.Answer.InsufficientEvidence || len(got.Sources) != 10 || !strings.Contains(got.Answer.Text, "agent_build_03 finished the corrected parser.") || slices.ContainsFunc(got.Sources, func(e assistant.Evidence) bool { return e.SourceID == originals[2] }) {
		t.Fatalf("enriched technical comparison lost coverage or reused the corrected source: sources=%d answer=%q plan=%+v err=%v", len(got.Sources), got.Answer.Text, got.Plan, err)
	}
	for i, id := range originals {
		if i != 2 && !slices.Contains(got.Answer.SourceIDs, id) {
			t.Fatalf("independent subject %s lost its citation: %+v", subjects[i], got.Answer.SourceIDs)
		}
	}
}

func TestTechnicalCorrectionRejectsSourceDeletionDuringGeneration(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns agent_build_01.", now)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns agent_build_01."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	// One read: this test pins that the read crossed by the deletion is rejected.
	c.askAttemptLimit = 1
	model := &deletingOriginalAnswerModel{store: store, id: old}
	c.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}, askModel: model, service: notes.NewService(store, nil, nil)}
	got, err := c.AskMemory(ctx, "Who owns agent_build_01?")
	if model.calls != 1 || model.err != nil || !errors.Is(err, ErrMemoryChanging) || len(got.Sources) != 0 {
		t.Fatalf("technical correction published after its source was deleted: %+v calls=%d modelErr=%v err=%v", got, model.calls, model.err, err)
	}
}
