package client

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestQuickHistoryRetainsCitedSourceHandlesAcrossAnswersOnly(t *testing.T) {
	id := strings.Repeat("a", 64)
	result := assistant.Result{Answer: assistant.Answer{Text: "Mira leads Aurora.", SourceIDs: []string{id}}, Sources: []assistant.Evidence{{SourceID: id, Text: "Mira leads Aurora."}}, Plan: assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira"}}
	turns := appendQuickConversation(nil, "Who is Mira?", result)
	result.Answer.SourceIDs[0] = strings.Repeat("b", 64)
	history := quickHistoryTurns(turns)
	if len(history) != 1 || len(history[0].SourceIDs) != 1 || history[0].SourceIDs[0] != id {
		t.Fatalf("lost or aliased answer provenance: %+v", history)
	}
	history[0].SourceIDs[0] = strings.Repeat("c", 64)
	if quickHistoryTurns(turns)[0].SourceIDs[0] != id {
		t.Fatal("history can mutate retained citations")
	}
	turns = appendQuickAction(turns, "Save a note", "Saved")
	if got := quickHistoryTurns(turns); len(got) != 0 {
		t.Fatal("private followup crossed action boundary", got)
	}
}

func TestMemoryContinuationReloadsEncryptedNoteAndForgetsDeletedSource(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store).WithNotes(notes.NewService(store, nil, nil)).WithDeletion(deleter)
	defer c.Close()
	note, err := c.AddNote("Mira leads the Aurora project.")
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.AskMemory(context.Background(), "Who is Mira?")
	if err != nil {
		t.Fatal(err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, "Who is Mira?", first))
	g := &namedSubjectAnswerGenerator{}
	got, err := assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(context.Background(), "Make it shorter", history)
	if err != nil || got.General || got.ConversationTurns != 1 || g.memoryCalls != 1 || len(g.packed.SourceIDs) != 1 || g.packed.SourceIDs[0] != note.SourceID || !strings.Contains(g.packed.User, "Mira leads the Aurora project.") {
		t.Fatal("continuation didn't reload original encrypted source", got, g.packed, err)
	}
	if _, err := c.DeleteSource(note.SourceID); err != nil {
		t.Fatal(err)
	}
	g = &namedSubjectAnswerGenerator{}
	got, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(context.Background(), "Make it shorter", history)
	if err != nil || g.memoryCalls != 0 || !got.Answer.InsufficientEvidence || len(got.Sources) != 0 {
		t.Fatal("deleted note came back through transcript", got, g.packed, err)
	}
}

func TestMemoryContinuationReloadsCurrentLibraryCorrection(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	ctx := context.Background()
	c := NewClient(store)
	defer c.Close()
	text := "Mira leads the OldProject project."
	source, _ := capture.SanitizeObservation("editor.app", "one.example", text, 4096)
	if err := store.PutObservationAt(ctx, source, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("fixture"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: text, SourceID: source.ContentID()}}}); err != nil {
		t.Fatal(err)
	}
	first, err := c.AskMemory(ctx, "Who is Mira?")
	if err != nil {
		t.Fatal(err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, "Who is Mira?", first))
	if err := c.ChangeInferredFact(ctx, enrich.EntityID(knowledge.Person, "Mira", "editor.app", "one.example"), enrich.FactID(source.ContentID(), text), "Mira now leads Aurora.", false); err != nil {
		t.Fatal(err)
	}
	g := &namedSubjectAnswerGenerator{}
	got, err := assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "What is her project?", history)
	if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Mira now leads Aurora.") || !strings.Contains(g.packed.User, `"origin":"user_correction"`) {
		t.Fatal("fresh correction missing from followup", got, g.packed, err)
	}
}

func TestTopicContinuationReplacesCitedCaptureWithItsCorrection(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns the Aurora project.", now)
	otherText := "Mira owns the Borealis project."
	other, err := capture.SanitizeObservation("editor.app", "work.example", otherText, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, other, now); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: other.ContentID(), ModelKey: enrich.ModelKey("direct-entity-correction"), End: len(otherText), Next: len(otherText), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: otherText, SourceID: other.ContentID()}}}); err != nil {
		t.Fatal(err)
	}
	_, unrelated := directEntityCorrectionSource(t, store, "Bob", "editor.app", "work.example", "Bob manages the Borealis project.", now)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Mira no longer owns Aurora; Alex owns it."); err != nil {
		t.Fatal(err)
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, enrich.FactID(other.ContentID(), otherText), "Mira no longer owns Borealis."); err != nil {
		t.Fatal(err)
	}
	if err := store.CorrectInferredFact(ctx, unrelated.ID, unrelated.Facts[0].ID, "Bob now manages Comet."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns the Aurora project for Mira and Bob?", Terms: []string{"aurora", "bob", "mira", "project"}, MatchOnly: true}
	got, err := c.RetrieveSources(ctx, plan, []string{old})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(got.Evidence, func(e assistant.Evidence) bool {
		return e.Origin == assistant.OriginUserCorrection && strings.Contains(e.Text, "Mira no longer owns Aurora; Alex owns it.")
	}) {
		t.Fatalf("follow-up lost the correction for its cited source: %+v", got.Evidence)
	}
	if slices.ContainsFunc(got.Evidence, func(e assistant.Evidence) bool {
		return e.SourceID == old || strings.Contains(e.Text, "Bob now manages Comet.") || strings.Contains(e.Text, "Mira no longer owns Borealis.")
	}) {
		t.Fatalf("follow-up included an outdated or unrelated claim: %+v", got.Evidence)
	}
	generic := plan
	generic.Question, generic.Terms = "Who owns the Aurora project?", []string{"aurora", "project"}
	withoutName, err := c.RetrieveSources(ctx, generic, []string{old})
	if err != nil || !slices.ContainsFunc(withoutName.Evidence, func(e assistant.Evidence) bool {
		return strings.Contains(e.Text, "Mira no longer owns Aurora; Alex owns it.")
	}) {
		t.Fatalf("linked correction was lost when the question omitted the person's name: %+v err=%v", withoutName.Evidence, err)
	}
	var correctionID string
	for _, item := range got.Evidence {
		if item.Origin == assistant.OriginUserCorrection {
			correctionID = item.SourceID
		}
	}
	again, err := c.RetrieveSources(ctx, plan, []string{correctionID})
	if err != nil || !slices.ContainsFunc(again.Evidence, func(e assistant.Evidence) bool {
		return strings.Contains(e.Text, "Mira no longer owns Aurora; Alex owns it.")
	}) || slices.ContainsFunc(again.Evidence, func(e assistant.Evidence) bool { return strings.Contains(e.Text, "Mira no longer owns Borealis.") }) {
		t.Fatalf("second rewrite widened a correction citation: %+v err=%v", again.Evidence, err)
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns Aurora; Mira advises him."); err != nil {
		t.Fatal(err)
	}
	updated, err := c.RetrieveSources(ctx, plan, []string{old})
	if err != nil || !slices.ContainsFunc(updated.Evidence, func(e assistant.Evidence) bool {
		return strings.Contains(e.Text, "Alex owns Aurora; Mira advises him.")
	}) {
		t.Fatalf("re-edited correction lost its cited source: %+v err=%v", updated.Evidence, err)
	}
	plan.Question = "Show the original source for Mira"
	original, err := c.RetrieveSources(ctx, plan, []string{old})
	if err != nil || !slices.ContainsFunc(original.Evidence, func(e assistant.Evidence) bool { return e.SourceID == old }) || slices.ContainsFunc(original.Evidence, func(e assistant.Evidence) bool { return e.Origin == assistant.OriginUserCorrection }) {
		t.Fatalf("explicit original did not preserve its source: %+v err=%v", original.Evidence, err)
	}
}

func TestTopicContinuationCanShowOriginalAfterCorrection(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns the Aurora project.", now)
	c := NewClient(store)
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns the Aurora project for Mira?", Terms: []string{"aurora", "mira", "project"}, MatchOnly: true}
	initial, err := c.RetrievePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	var inferredID string
	for _, item := range initial.Evidence {
		if item.Origin == assistant.OriginInferred && strings.Contains(item.Text, "Mira owns the Aurora project.") {
			inferredID = item.SourceID
		}
	}
	if inferredID == "" {
		t.Fatalf("fixture missing cited Library inference: %+v", initial.Evidence)
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Mira no longer owns Aurora; Alex owns it."); err != nil {
		t.Fatal(err)
	}
	updated, err := c.RetrieveSources(ctx, plan, []string{inferredID})
	if err != nil || !slices.ContainsFunc(updated.Evidence, func(e assistant.Evidence) bool {
		return e.Origin == assistant.OriginUserCorrection && strings.Contains(e.Text, "Mira no longer owns Aurora; Alex owns it.")
	}) {
		t.Fatalf("inferred Library citation did not advance to correction: %+v err=%v", updated.Evidence, err)
	}
	history := []assistant.Turn{{Question: plan.Question, Plan: plan, SourceIDs: []string{old}}}
	g := &namedSubjectAnswerGenerator{}
	_, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Make it shorter", history)
	if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Mira no longer owns Aurora; Alex owns it.") || strings.Contains(g.packed.User, "Mira owns the Aurora project.") {
		t.Fatalf("conversational rewrite did not use the correction: calls=%d context=%q err=%v", g.memoryCalls, g.packed.User, err)
	}
	g = &namedSubjectAnswerGenerator{}
	_, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Show the original source", history)
	if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Mira owns the Aurora project.") || strings.Contains(g.packed.User, "Mira no longer owns Aurora") {
		t.Fatalf("explicit original was replaced during follow-up: calls=%d context=%q err=%v", g.memoryCalls, g.packed.User, err)
	}
}

func TestCorrectionCitationFollowupWithoutSubjectName(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns the Aurora project.", now)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Alex owns Aurora; Mira advises him."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns the Aurora project?", Terms: []string{"aurora", "project"}, MatchOnly: true}
	first, err := c.RetrieveSources(ctx, plan, []string{old})
	if err != nil || len(first.Evidence) != 1 || first.Evidence[0].Origin != assistant.OriginUserCorrection {
		t.Fatalf("fixture missing source-specific correction: %+v err=%v", first.Evidence, err)
	}
	answer := assistant.Result{Plan: plan, Sources: first.Evidence, Answer: assistant.Answer{Text: "Alex owns Aurora.", SourceIDs: []string{first.Evidence[0].SourceID}}}
	turns := appendQuickConversation(nil, plan.Question, answer)
	history := quickHistoryTurns(turns)
	if history[0].CorrectionSubjects[first.Evidence[0].SourceID] != entity.ID {
		t.Fatalf("native history lost correction subject: %+v", history)
	}
	history[0].CorrectionSubjects[first.Evidence[0].SourceID] = "changed"
	history = quickHistoryTurns(turns)
	if history[0].CorrectionSubjects[first.Evidence[0].SourceID] != entity.ID {
		t.Fatal("a copied history mutated the retained correction hint")
	}
	g := &namedSubjectAnswerGenerator{}
	_, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Make it shorter", history)
	if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Alex owns Aurora; Mira advises him.") || strings.Contains(g.packed.User, entity.ID) {
		t.Fatalf("unnamed subject correction was lost in conversation: calls=%d context=%q err=%v", g.memoryCalls, g.packed.User, err)
	}
	replayed, err := c.RetrieveSourcesWithCorrectionSubjects(ctx, plan, history[0].SourceIDs, history[0].CorrectionSubjects)
	if err != nil || len(replayed.Evidence) != 1 || replayed.Evidence[0].CorrectionSubjectID != entity.ID {
		t.Fatalf("reloaded correction lost its subject hint: %+v err=%v", replayed.Evidence, err)
	}
	second := assistant.Result{Plan: plan, Sources: replayed.Evidence, Answer: assistant.Answer{Text: "Alex owns Aurora.", SourceIDs: []string{replayed.Evidence[0].SourceID}}}
	again := quickHistoryTurns(appendQuickConversation(nil, "Make it shorter", second))
	g = &namedSubjectAnswerGenerator{}
	_, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Make it shorter", again)
	if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Alex owns Aurora; Mira advises him.") {
		t.Fatalf("repeated unnamed correction follow-up lost its evidence: calls=%d context=%q err=%v", g.memoryCalls, g.packed.User, err)
	}
	_, other := directEntityCorrectionSource(t, store, "Bob", "editor.app", "work.example", "Bob owns Borealis.", now)
	forged, err := c.RetrieveSourcesWithCorrectionSubjects(ctx, plan, []string{first.Evidence[0].SourceID}, map[string]string{first.Evidence[0].SourceID: other.ID})
	if err != nil || len(forged.Evidence) != 0 {
		t.Fatalf("unverified subject hint returned unrelated evidence: %+v err=%v", forged.Evidence, err)
	}
	forgedPlan := plan
	forgedPlan.Question = "Show the original source"
	forged, err = c.RetrieveSourcesWithCorrectionSubjects(ctx, forgedPlan, []string{first.Evidence[0].SourceID}, map[string]string{first.Evidence[0].SourceID: other.ID})
	if err != nil || len(forged.Evidence) != 0 {
		t.Fatalf("unverified subject hint exposed an unrelated original: %+v err=%v", forged.Evidence, err)
	}
	scoped := plan
	scoped.Question, scoped.AppIDs = "Show the original source", []string{"another.app"}
	outside, err := c.RetrieveSourcesWithCorrectionSubjects(ctx, scoped, []string{first.Evidence[0].SourceID}, history[0].CorrectionSubjects)
	if err != nil || len(outside.Evidence) != 0 {
		t.Fatalf("original bypassed the app filter: %+v err=%v", outside.Evidence, err)
	}
	scoped = plan
	scoped.Question = "Show the original source"
	scoped.Scope = assistant.Scope{Start: now.Add(time.Hour), End: now.Add(2 * time.Hour), Explicit: true}
	outside, err = c.RetrieveSourcesWithCorrectionSubjects(ctx, scoped, []string{first.Evidence[0].SourceID}, history[0].CorrectionSubjects)
	if err != nil || len(outside.Evidence) != 0 {
		t.Fatalf("original bypassed the time filter: %+v err=%v", outside.Evidence, err)
	}
	scoped.Scope = assistant.Scope{Start: now.Add(-time.Hour), End: now.Add(time.Hour), Explicit: true}
	inside, err := c.RetrieveSourcesWithCorrectionSubjects(ctx, scoped, []string{first.Evidence[0].SourceID}, history[0].CorrectionSubjects)
	if err != nil || len(inside.Evidence) != 1 || inside.Evidence[0].SourceID != old {
		t.Fatalf("original inside the explicit time scope was lost: %+v err=%v", inside.Evidence, err)
	}
	for _, question := range []string{"Show the original source", "Show original", "Show the original"} {
		g = &namedSubjectAnswerGenerator{}
		_, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, question, history)
		if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Mira owns the Aurora project.") || strings.Contains(g.packed.User, "Alex owns Aurora") {
			t.Fatalf("%q did not recover its original: calls=%d context=%q err=%v", question, g.memoryCalls, g.packed.User, err)
		}
	}
	if err := store.DeleteObservationRecord(ctx, old); err != nil {
		t.Fatal(err)
	}
	g = &namedSubjectAnswerGenerator{}
	got, err := assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Show the original source", history)
	if err != nil || g.memoryCalls != 0 || !got.Answer.InsufficientEvidence || len(got.Sources) != 0 {
		t.Fatalf("deleted original resurfaced through correction: %+v context=%q err=%v", got, g.packed.User, err)
	}
	g = &namedSubjectAnswerGenerator{}
	_, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Make it shorter", history)
	if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "Alex owns Aurora; Mira advises him.") {
		t.Fatalf("deleting the original erased the user correction: calls=%d context=%q err=%v", g.memoryCalls, g.packed.User, err)
	}
	if err := store.DeleteInferredKnowledge(ctx, entity.ID); err != nil {
		t.Fatal(err)
	}
	g = &namedSubjectAnswerGenerator{}
	got, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Make it shorter", history)
	if err != nil || g.memoryCalls != 0 || !got.Answer.InsufficientEvidence || len(got.Sources) != 0 {
		t.Fatalf("deleted correction resurfaced through subject hint: %+v context=%q err=%v", got, g.packed.User, err)
	}
}

type deletingOriginalAnswerModel struct {
	store *durable.Store
	id    string
	err   error
	calls int
}

func (*deletingOriginalAnswerModel) CloseIdleConnections() {}
func (*deletingOriginalAnswerModel) CountInputTokens(context.Context, string, string) (int, error) {
	return 100, nil
}
func (m *deletingOriginalAnswerModel) Generate(ctx context.Context, packed assistant.PackedContext, _ int) (assistant.ModelAnswer, error) {
	m.calls++
	m.err = m.store.DeleteObservationRecord(ctx, m.id)
	return assistant.ModelAnswer{Text: "Mira owned Aurora.", SourceIDs: append([]string(nil), packed.SourceIDs...)}, m.err
}

func TestCorrectionOriginalFollowupRejectsDeletionDuringGeneration(t *testing.T) {
	for _, technical := range []bool{false, true} {
		t.Run(map[bool]string{false: "topic", true: "technical"}[technical], func(t *testing.T) {
			ctx := context.Background()
			_, store, now := todayTaskClient(t)
			original, correction := "Mira owns the Aurora project.", "Alex owns Aurora."
			plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns the Aurora project?", Terms: []string{"aurora", "project"}, MatchOnly: true}
			if technical {
				original, correction = "Mira owns agent_build_01.", "Alex owns agent_build_01."
				plan.Question, plan.Terms, plan.TechnicalSubjects = "Who owns agent_build_01?", []string{"01", "agent", "build"}, []string{"agent_build_01"}
			}
			old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", original, now)
			if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, correction); err != nil {
				t.Fatal(err)
			}
			c := NewClient(store)
			defer c.Close()
			// One read: this test pins that the read crossed by the deletion is rejected.
			c.askAttemptLimit = 1
			first, err := c.RetrieveSources(ctx, plan, []string{old})
			if err != nil || len(first.Evidence) != 1 {
				t.Fatalf("fixture missing correction: %+v err=%v", first.Evidence, err)
			}
			answer := assistant.Result{Plan: plan, Sources: first.Evidence, Answer: assistant.Answer{Text: "Alex owns Aurora.", SourceIDs: []string{first.Evidence[0].SourceID}}}
			history := quickHistoryTurns(appendQuickConversation(nil, plan.Question, answer))
			model := &deletingOriginalAnswerModel{store: store, id: old}
			c.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}, askModel: model, service: notes.NewService(store, nil, nil)}
			got, err := c.AskMemoryWithHistory(ctx, "Show the original source", history)
			if model.calls != 1 || model.err != nil || !errors.Is(err, ErrMemoryChanging) || len(got.Sources) != 0 {
				t.Fatalf("original published after deletion: answer=%+v calls=%d modelErr=%v err=%v", got, model.calls, model.err, err)
			}
		})
	}
}

func TestTechnicalSourceFollowupRejectsDeletionDuringGeneration(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, _ := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns agent_build_01.", now)
	c := NewClient(store)
	defer c.Close()
	// One read: this test pins that the read crossed by the deletion is rejected.
	c.askAttemptLimit = 1
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns agent_build_01?", Terms: []string{"01", "agent", "build"}, TechnicalSubjects: []string{"agent_build_01"}, MatchOnly: true}
	history := []assistant.Turn{{Question: plan.Question, Plan: plan, Answer: "Mira owns it.", SourceIDs: []string{old}}}
	model := &deletingOriginalAnswerModel{store: store, id: old}
	c.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}, askModel: model, service: notes.NewService(store, nil, nil)}
	got, err := c.AskMemoryWithHistory(ctx, "Make it shorter", history)
	if model.calls != 1 || model.err != nil || !errors.Is(err, ErrMemoryChanging) || len(got.Sources) != 0 {
		t.Fatalf("technical follow-up published after deletion: answer=%+v calls=%d modelErr=%v err=%v", got, model.calls, model.err, err)
	}
}

func TestSourceFollowupRejectsAnEpochChangeDuringHydration(t *testing.T) {
	data := &followupChangingData{testData: &testData{}}
	c := NewClient(data)
	defer c.Close()
	data.change = func() { c.NotifyMemoryChanging(); c.NotifyMemoryStable() }
	got, err := c.RetrieveSources(context.Background(), assistant.Plan{Kind: assistant.KindLookup, Question: "Who is Mira?", Terms: []string{"mira"}}, []string{strings.Repeat("a", 64)})
	if !errors.Is(err, ErrMemoryChanging) || len(got.Evidence) != 0 {
		t.Fatal("stale hydration escaped mutation fence", got, err)
	}
}

type followupChangingData struct {
	*testData
	change func()
}

func (d *followupChangingData) GetObservation(context.Context, string) (capture.SanitizedObservation, bool, error) {
	d.change()
	return capture.SanitizedObservation{}, false, nil
}

func TestTimeFollowupRecomputesCurrentRecordedActivity(t *testing.T) {
	f := newAskFixture(t)
	defer f.client.Close()
	p := todayPlan(assistant.KindTime, slackApp)
	p.Question = "How much time did I spend in Slack today?"
	p.AppNames = []string{"Slack"}
	got, err := f.client.RetrieveSources(context.Background(), p, nil)
	if err != nil || len(got.Evidence) != 1 || !strings.Contains(got.Evidence[0].Text, "1h 30m") || !strings.Contains(got.Evidence[0].Text, "foreground") {
		t.Fatal("time followup lacks current structured evidence", got, err)
	}
	f.data.activity = nil
	got, err = f.client.RetrieveSources(context.Background(), p, nil)
	if err != nil || len(got.Evidence) != 0 {
		t.Fatal("stale activity reappeared", got, err)
	}
}

func TestSourceFollowupCannotBypassANewExplicitTimeScope(t *testing.T) {
	f := newAskFixture(t)
	defer f.client.Close()
	p := todayPlan(assistant.KindLookup, waApp)
	p.Question = "Anna invoice"
	p.Terms = []string{"anna", "invoice"}
	p.MatchOnly = true
	got, err := f.client.RetrieveSources(context.Background(), p, []string{f.ids["wa-old"]})
	if err != nil || len(got.Evidence) != 0 {
		t.Fatal("old citation bypassed explicit time filter", got, err)
	}
}

// A factual followup asks for new evidence about an already identified person.
// It must not be restricted to the biography cited in the preceding answer.
func TestFactualFollowupFindsNewSourceUnderInheritedSubjectAndCurrentFilters(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store).WithDeletion(deleter)
	defer c.Close()
	ctx := context.Background()
	now := time.Now()
	yesterday := time.Date(now.Year(), now.Month(), now.Day()-1, 12, 0, 0, 0, now.Location())
	c.askNow = func() time.Time { return now }
	bio, _ := capture.SanitizeObservation("notes.app", "", "Mira is our engineering colleague. BIO_ONLY", 1024)
	work, _ := capture.SanitizeObservation(slackApp, "", "Mira: I am working on the Aurora rollback. NEW_WORK", 1024)
	unrelated, _ := capture.SanitizeObservation(slackApp, "", "Ada: I am working on the unrelated release. UNRELATED_WORK", 1024)
	for _, row := range []struct {
		o  capture.SanitizedObservation
		at time.Time
	}{{bio, now}, {work, yesterday}, {unrelated, yesterday.Add(time.Hour)}} {
		if err := store.PutObservationAt(ctx, row.o, row.at); err != nil {
			t.Fatal(err)
		}
	}
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Terms: []string{"mira"}, Question: "Who is Mira?", MatchOnly: true}
	first := assistant.Result{Plan: plan, Answer: assistant.Answer{Text: "Mira is a colleague. OLD_BIO_ANSWER", SourceIDs: []string{bio.ContentID()}}, Sources: []assistant.Evidence{{SourceID: bio.ContentID(), AppID: bio.AppID(), Text: bio.Text()}}}
	history := quickHistoryTurns(appendQuickConversation(nil, "Who is Mira?", first))
	for _, question := range []string{"What was she working on in Slack yesterday?", "What is her project?"} {
		t.Run(question, func(t *testing.T) {
			g := &namedSubjectAnswerGenerator{}
			got, err := assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, question, history)
			if err != nil || g.memoryCalls != 1 || !strings.Contains(g.packed.User, "NEW_WORK") || strings.Contains(g.packed.User, "UNRELATED_WORK") || !slices.Contains(g.packed.SourceIDs, work.ContentID()) {
				t.Fatal("factual followup lost fresh subject-matching source", got, g.packed, err)
			}
			if strings.Contains(question, "yesterday") && (strings.Contains(g.packed.User, "OLD_BIO_ANSWER") || strings.Contains(g.packed.User, "BIO_ONLY") || got.ConversationTurns != 0) {
				t.Fatal("new filters admitted old out-of-scope prose", got, g.packed)
			}
		})
	}
	// Transformations retain their original source boundary.
	g := &namedSubjectAnswerGenerator{}
	got, err := assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "Make it shorter", history)
	if err != nil || g.memoryCalls != 1 || strings.Contains(g.packed.User, "NEW_WORK") || len(g.packed.SourceIDs) != 1 || g.packed.SourceIDs[0] != bio.ContentID() {
		t.Fatal("rewrite expanded into uncited work sources", got, g.packed, err)
	}
	// New evidence can answer a factual question after the original biography
	// was deleted, without carrying its old answer into the request.
	if _, err := c.DeleteSource(bio.ContentID()); err != nil {
		t.Fatal(err)
	}
	g = &namedSubjectAnswerGenerator{}
	got, err = assistant.NewService(c, g, integrationTokenCounter{}, assistant.ContextTokenLimit).WithPersonalContext(true).AskWithHistory(ctx, "What is her project?", history)
	if err != nil || g.memoryCalls != 1 || !slices.Contains(g.packed.SourceIDs, work.ContentID()) || slices.Contains(g.packed.SourceIDs, bio.ContentID()) || strings.Contains(g.packed.User, "OLD_BIO_ANSWER") || got.ConversationTurns != 0 {
		t.Fatal("new factual answer revived deleted biography", got, g.packed, err)
	}
}
