package client

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

const directOriginalOwnership = "Mira owns the vendor contract renewal."
const directCorrectedOwnership = "Mira no longer owns the vendor contract; Alex owns it."

func directEntityCorrectionSource(t *testing.T, store *durable.Store, name, app, domain, text string, at time.Time) (string, knowledge.Entity) {
	t.Helper()
	ctx := context.Background()
	o, err := capture.SanitizeObservation(app, domain, text, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, o, at); err != nil {
		t.Fatal(err)
	}
	return o.ContentID(), directEntityEnrichSource(t, store, name, o.ContentID(), text)
}

func directEntityEnrichSource(t *testing.T, store *durable.Store, name, sourceID, text string) knowledge.Entity {
	t.Helper()
	ctx := context.Background()
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: sourceID, ModelKey: enrich.ModelKey("direct-entity-correction"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: name, Fact: text, SourceID: sourceID}}}); err != nil {
		t.Fatal(err)
	}
	entities, err := store.FindInferredKnowledge(ctx, name)
	if err != nil || len(entities) != 1 || len(entities[0].Facts) != 1 {
		t.Fatal("missing inferred fixture", entities, err)
	}
	return entities[0]
}

func TestDirectEntitySummaryHonorsSavedCorrectionOfflineAndApple(t *testing.T) {
	for _, apple := range []bool{false, true} {
		t.Run(map[bool]string{false: "offline", true: "apple"}[apple], func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(testdir.Private(t), "memory.db")
			key := securestore.OfflineFixtureKey()
			store, err := durable.OpenDurable(path, key, durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			original, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", directOriginalOwnership, time.Now().Add(-time.Hour))
			if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, directCorrectedOwnership); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = durable.OpenDurable(path, key, durable.OpenExisting)
			if err != nil {
				t.Fatal(err)
			}
			c := NewClient(store)
			defer c.Close()
			model := &singleSearchModel{answer: assistant.ModelAnswer{InsufficientEvidence: true}}
			if apple {
				c.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}, askModel: model, service: notes.NewService(store, nil, nil)}
			}
			got, err := c.AskMemory(ctx, "What do you remember about Mira?")
			if err != nil || !got.Direct || got.Answer.InsufficientEvidence || !strings.Contains(got.Answer.Text, directCorrectedOwnership) || strings.Contains(got.Answer.Text, directOriginalOwnership) || len(got.Sources) != 1 || got.Sources[0].SourceID == original || got.Sources[0].Origin != assistant.OriginUserCorrection || model.answerCalls != 0 || model.calls != 0 {
				t.Fatalf("direct entity ignored correction authority: direct=%t answer=%q sources=%+v model-calls=%d/%d err=%v", got.Direct, got.Answer.Text, got.Sources, model.answerCalls, model.calls, err)
			}
			page, err := store.SearchExact(ctx, search.ExactQuery{Terms: []string{"mira"}, TopK: 3, MaxRows: 48, MaxBytes: search.MaxIndexBytes})
			if err != nil || len(page.Hits) != 1 || page.Hits[0].SourceID != original {
				t.Fatal("correction changed the authoritative searchable original", page, err)
			}
		})
	}
}

func TestDirectEntitySummaryDoesNotReviveDismissedFact(t *testing.T) {
	c := libraryNameFixture(t, "Mira")
	store := c.data.(*durable.Store)
	ctx := context.Background()
	entities, err := store.FindInferredKnowledge(ctx, "Mira")
	if err != nil || len(entities) != 1 {
		t.Fatal(entities, err)
	}
	if err := store.DismissInferredFact(ctx, entities[0].ID, entities[0].Facts[0].ID); err != nil {
		t.Fatal(err)
	}
	got, err := c.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !got.Direct || !got.Answer.InsufficientEvidence || len(got.Sources) != 0 || strings.Contains(got.Answer.Text, directOriginalOwnership) {
		t.Fatalf("direct/fallback resurrected dismissed text: direct=%t insufficient=%t answer=%q sources=%d err=%v", got.Direct, got.Answer.InsufficientEvidence, got.Answer.Text, len(got.Sources), err)
	}
}

func TestDirectEntityCorrectionKeepsFoldedNameAndScope(t *testing.T) {
	ctx := context.Background()
	store := foldAskStore(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	_, entity := directEntityCorrectionSource(t, store, "José", "editor.app", "work.example", "José owns the vendor contract renewal.", now.Add(-time.Hour))
	const correction = "José no longer owns the contract; Alex owns it."
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, correction); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return now }
	base := assistant.Plan{Kind: assistant.KindEntity, Entity: "Jose", Question: "What do you know about Jose?", Terms: []string{"jose"}}
	for _, tc := range []struct {
		name        string
		apps, hosts []string
		start, end  time.Time
		want        bool
	}{
		{name: "folded", want: true},
		{name: "matching-context", apps: []string{"editor.app"}, hosts: []string{"work.example"}, want: true},
		{name: "other-app", apps: []string{"com.apple.mail"}},
		{name: "other-domain", hosts: []string{"other.example"}},
		{name: "supported-date", start: now.Add(-2 * time.Hour), end: now, want: true},
		{name: "outside-date", start: now.Add(-30 * time.Minute), end: now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := base
			plan.AppIDs, plan.Domains = tc.apps, tc.hosts
			plan.Scope = assistant.Scope{Start: tc.start, End: tc.end}
			got, _, err := c.AnswerDirect(ctx, plan)
			if err != nil || strings.Contains(got.Text, correction) != tc.want || strings.Contains(got.Text, "José owns the vendor contract renewal.") {
				t.Fatalf("correction escaped its exact subject/context/date: answer=%q want=%t err=%v", got.Text, tc.want, err)
			}
		})
	}
}

func TestDirectEntityCorrectionDoesNotOverrideAnotherAppContext(t *testing.T) {
	ctx := context.Background()
	store := foldAskStore(t)
	_, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", directOriginalOwnership, time.Now().Add(-time.Hour))
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, directCorrectedOwnership); err != nil {
		t.Fatal(err)
	}
	const other = "Mira coordinates the finance review."
	o, err := capture.SanitizeObservation("com.apple.mail", "other.example", other, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, o, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "What do you know about Mira?", AppIDs: []string{"com.apple.mail"}, Domains: []string{"other.example"}}
	got, handled, err := c.AnswerDirect(ctx, plan)
	if err != nil || !handled || !strings.Contains(got.Text, other) || strings.Contains(got.Text, directCorrectedOwnership) || len(got.Sources) != 1 || got.Sources[0].SourceID != o.ContentID() {
		t.Fatalf("one context's correction replaced another context: answer=%q sources=%+v err=%v", got.Text, got.Sources, err)
	}
}

func TestDirectEntityCorrectionSuppressesOriginalWhenLegacyCorrectionIsUndated(t *testing.T) {
	ctx := context.Background()
	store := foldAskStore(t)
	now := time.Now()
	_, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", directOriginalOwnership, now.Add(-time.Minute))
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, directCorrectedOwnership); err != nil {
		t.Fatal(err)
	}
	entities, err := store.FindInferredKnowledge(ctx, "Mira")
	if err != nil || len(entities) != 1 {
		t.Fatal(entities, err)
	}
	entities[0].Facts[0].Supersedes = nil
	c := NewClient(&datedLegacyCorrectionReader{Store: store, entity: entities[0]})
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "What do you remember about Mira?", Scope: assistant.Scope{Start: now.Add(-time.Hour), End: now}}
	got, handled, err := c.AnswerDirect(ctx, plan)
	if err != nil || !handled || !got.InsufficientEvidence || len(got.Sources) != 0 || strings.Contains(got.Text, directOriginalOwnership) || strings.Contains(got.Text, directCorrectedOwnership) {
		t.Fatalf("excluded undated correction revived its old capture: handled=%t answer=%q sources=%d err=%v", handled, got.Text, len(got.Sources), err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	got, _, err = c.AnswerDirect(canceled, plan)
	if !errors.Is(err, context.Canceled) || len(got.Sources) != 0 {
		t.Fatalf("canceled correction lookup returned evidence: sources=%d err=%v", len(got.Sources), err)
	}
}

func TestDirectEntityCorrectionPreservesNoteRevisionAndDeletionGates(t *testing.T) {
	ctx := context.Background()
	store := foldAskStore(t)
	c := NewClient(store)
	defer c.Close()
	note, err := store.CreateNoteDocument(ctx, directOriginalOwnership, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	entity := directEntityEnrichSource(t, store, "Mira", note.SourceID, directOriginalOwnership)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, directCorrectedOwnership); err != nil {
		t.Fatal(err)
	}
	updated, err := store.UpdateNoteDocument(ctx, note.ID, note.Revision, "The current note is about a different project.", time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, deleted := range []bool{false, true} {
		if deleted {
			if err := store.DeleteNoteDocument(ctx, updated.ID, updated.Revision); err != nil {
				t.Fatal(err)
			}
		}
		got, err := c.AskMemory(ctx, "What do you remember about Mira?")
		if err != nil || strings.Contains(got.Answer.Text, directOriginalOwnership) {
			t.Fatalf("old note text reappeared after revision/deletion: deleted=%t answer=%q err=%v", deleted, got.Answer.Text, err)
		}
		for _, source := range got.Sources {
			if source.SourceID == note.SourceID || source.SourceID == updated.SourceID {
				t.Fatal("historical/deleted note granted a current citation", deleted, source.SourceID)
			}
		}
	}
}

func TestDirectEntityCorrectionReportsSampledContextsAndPendingIndex(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint("pending=", pending), func(t *testing.T) {
			ctx := context.Background()
			store := foldAskStore(t)
			for i := 0; i < 4; i++ {
				domain := fmt.Sprintf("team%d.example", i)
				original := fmt.Sprintf("Mira owns contract %d.", i)
				o, err := capture.SanitizeObservation("editor.app", domain, original, 4096)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.PutObservationAt(ctx, o, time.Now().Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
				if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: o.ContentID(), ModelKey: enrich.ModelKey("direct-contexts"), End: len(original), Next: len(original), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: original, SourceID: o.ContentID()}}}); err != nil {
					t.Fatal(err)
				}
				entities, err := store.FindInferredKnowledge(ctx, "Mira")
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, entity := range entities {
					if entity.Inference != nil && entity.Inference.Domain == domain {
						found = true
						if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, fmt.Sprintf("Mira no longer owns contract %d; Alex owns it.", i)); err != nil {
							t.Fatal(err)
						}
					}
				}
				if !found {
					t.Fatal("missing independent correction context", domain)
				}
			}
			if pending {
				var body strings.Builder
				for i := 0; i <= search.InlineObservationTerms; i++ {
					fmt.Fprintf(&body, "term%03d ", i)
				}
				o, err := capture.SanitizeObservation("editor.app", "pending.example", body.String(), 4096)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.PutObservation(ctx, o); err != nil {
					t.Fatal(err)
				}
			}
			if actual, err := store.ExactIndexPending(ctx); err != nil || actual != pending {
				t.Fatal("invalid pending fixture", actual, err)
			}
			c := NewClient(store)
			defer c.Close()
			got, err := c.AskMemory(ctx, "What do you remember about Mira?")
			if err != nil || !got.Direct || len(got.Sources) != 3 || !got.CoverageLimited || got.IndexingPending != pending || strings.Contains(got.Answer.Text, "Mira owns contract") {
				t.Fatalf("sampled direct answer hid coverage: direct=%t sources=%d limited=%t pending=%t want-pending=%t answer=%q err=%v", got.Direct, len(got.Sources), got.CoverageLimited, got.IndexingPending, pending, got.Answer.Text, err)
			}
		})
	}
}

type directAlwaysBudgetStore struct{ *durable.Store }

func (s directAlwaysBudgetStore) SearchExact(context.Context, search.ExactQuery) (search.ExactPage, error) {
	return search.ExactPage{}, search.ErrIndexBudget
}

type directSecondScopeBudgetStore struct{ *durable.Store }

func (s directSecondScopeBudgetStore) SearchExact(ctx context.Context, query search.ExactQuery) (search.ExactPage, error) {
	if query.Domain == "blocked.example" {
		return search.ExactPage{}, search.ErrIndexBudget
	}
	return s.Store.SearchExact(ctx, query)
}

type directSecondScopeEmptyStore struct{ *durable.Store }

func (s directSecondScopeEmptyStore) SearchExact(ctx context.Context, query search.ExactQuery) (search.ExactPage, error) {
	if query.Domain == "blocked.example" {
		return search.ExactPage{}, nil
	}
	return s.Store.SearchExact(ctx, query)
}

type directMultiSourceStore struct {
	*durable.Store
	entity knowledge.Entity
}

func (s directMultiSourceStore) FindInferredKnowledgeByNamesInScope(context.Context, []string, int, []string, []string) ([]knowledge.Entity, bool, error) {
	return []knowledge.Entity{s.entity}, false, nil
}

func TestDirectEntityBudgetFallbackPreservesCorrectionAuthority(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	_, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", directOriginalOwnership, now)
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, directCorrectedOwnership); err != nil {
		t.Fatal(err)
	}
	client := NewClient(directAlwaysBudgetStore{store})
	defer client.Close()
	result, err := client.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !result.CoverageLimited || !strings.Contains(result.Answer.Text, directCorrectedOwnership) {
		t.Fatalf("correction was not preserved: %+v err=%v", result, err)
	}
	for _, source := range result.Sources {
		if strings.Contains(source.Text, directOriginalOwnership) {
			t.Fatalf("suppressed original appeared in budget fallback: %+v", source)
		}
	}
}

func TestDirectEntityBudgetFallbackHonorsAppScope(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	_, _ = directEntityCorrectionSource(t, store, "Mira", "private.app", "private.example", "Mira owns the private contract.", now)
	manual := knowledge.Entity{ID: "mira-manual", Kind: knowledge.Person, Name: "Mira", State: knowledge.Confirmed, Facts: []knowledge.Fact{{ID: "manual", Text: "Mira has a private authored detail.", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}}}
	if err := store.PutKnowledgeEntity(ctx, manual); err != nil {
		t.Fatal(err)
	}
	client := NewClient(directAlwaysBudgetStore{store})
	defer client.Close()
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "Who is Mira?", AppIDs: []string{"public.app"}}
	result, handled, err := client.directEntitySummary(ctx, plan)
	if err != nil || !handled || !result.CoverageLimited {
		t.Fatalf("scope fallback failed: %+v handled=%t err=%v", result, handled, err)
	}
	for _, source := range result.Sources {
		if strings.Contains(source.Text, "private") {
			t.Fatalf("out-of-scope Library evidence leaked: %+v", source)
		}
	}
}

func TestDirectEntityBudgetFallbackWithUnreadCorrectionDoesNotAssertStaleFacts(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	var lastID, lastText string
	for i := 0; i <= knowledge.MaxFacts; i++ {
		text := fmt.Sprintf("Mira owns the project detail %03d.", i)
		source, err := capture.SanitizeObservation("editor.app", "blocked.example", text, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutObservationAt(ctx, source, now); err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("overflow-correction"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: text, SourceID: source.ContentID()}}}
		if err := store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
		lastID, lastText = source.ContentID(), text
	}
	id := enrich.EntityID(knowledge.Person, "Mira", "editor.app", "blocked.example")
	if err := store.CorrectInferredFact(ctx, id, enrich.FactID(lastID, lastText), "Mira no longer owns the project."); err != nil {
		t.Fatal(err)
	}
	prior, err := capture.SanitizeObservation("editor.app", "work.example", "Mira owns the earlier project.", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, prior, now); err != nil {
		t.Fatal(err)
	}
	multi := NewClient(directSecondScopeBudgetStore{store})
	defer multi.Close()
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "What do you remember about Mira?", AppIDs: []string{"editor.app"}, Domains: []string{"work.example", "blocked.example"}}
	matched, err := store.SearchExact(ctx, search.ExactQuery{Terms: []string{"mira"}, AppID: "editor.app", Domain: "work.example", TopK: 3, MaxRows: 48, MaxBytes: search.MaxIndexBytes})
	if err != nil || len(matched.Hits) != 1 {
		t.Fatalf("first scope did not yield a hit: %+v %v", matched, err)
	}
	got, handled, err := multi.directEntitySummary(ctx, plan)
	if err != nil || !handled || !got.CoverageLimited || got.InsufficientEvidence || len(got.Sources) != 1 || got.Sources[0].Origin != assistant.OriginUserCorrection || !strings.Contains(got.Text, "Mira no longer owns the project.") || strings.Contains(got.Text, "earlier project") {
		t.Fatalf("prior scope hit escaped correction authority or correction was lost: %+v handled=%t err=%v", got, handled, err)
	}
	successful := NewClient(directSecondScopeEmptyStore{store})
	defer successful.Close()
	got, handled, err = successful.directEntitySummary(ctx, plan)
	if err != nil || !handled || !got.CoverageLimited || got.InsufficientEvidence || len(got.Sources) != 1 || got.Sources[0].Origin != assistant.OriginUserCorrection || !strings.Contains(got.Text, "Mira no longer owns the project.") || strings.Contains(got.Text, "earlier project") {
		t.Fatalf("search escaped correction authority or correction was lost: %+v handled=%t err=%v", got, handled, err)
	}
	client := NewClient(directAlwaysBudgetStore{store})
	defer client.Close()
	result, err := client.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !result.CoverageLimited || result.Answer.InsufficientEvidence || len(result.Sources) != 1 || result.Sources[0].Origin != assistant.OriginUserCorrection || !strings.Contains(result.Answer.Text, "Mira no longer owns the project.") || strings.Contains(result.Answer.Text, lastText) {
		t.Fatalf("unread correction was lost or an unsupported assertion escaped: %+v err=%v", result, err)
	}
	// The ordinary topic lookup must honor the same correction authority as
	// the direct identity shortcut, even when the stale source is an exact hit.
	lookup := NewClient(store)
	defer lookup.Close()
	lookupPlan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns project detail 128 for Mira?", Terms: []string{"128", "detail", "mira", "project"}, MatchOnly: true}
	gotLookup, err := lookup.RetrievePlan(ctx, lookupPlan)
	if err != nil || !gotLookup.Diagnosis.LibraryRecallLimited {
		t.Fatalf("topic lookup did not disclose unread correction authority: %+v err=%v", gotLookup.Diagnosis, err)
	}
	corrected := false
	for _, item := range gotLookup.Evidence {
		if item.SourceID == lastID || strings.Contains(item.Text, lastText) {
			t.Fatalf("topic lookup returned superseded source with unread correction: %+v", item)
		}
		corrected = corrected || strings.Contains(item.Text, "Mira no longer owns the project.")
	}
	if !corrected {
		t.Fatal("topic lookup failed to recover the later correction")
	}
	historicalPlan := lookupPlan
	historicalPlan.Question = "What did I read about Mira project detail 128?"
	historical, err := lookup.RetrievePlan(ctx, historicalPlan)
	if err != nil || !slices.ContainsFunc(historical.Evidence, func(item assistant.Evidence) bool { return item.SourceID == lastID }) {
		t.Fatalf("historical source request lost original evidence: %+v err=%v", historical, err)
	}
	for _, question := range []string{
		"What did I read about Mira project detail 128, and who owns it now?",
		"What did I read about Mira project detail 128, tell me her role?",
	} {
		mixedPlan := lookupPlan
		mixedPlan.Question = question
		mixed, err := lookup.RetrievePlan(ctx, mixedPlan)
		if err != nil || slices.ContainsFunc(mixed.Evidence, func(item assistant.Evidence) bool {
			return item.SourceID == lastID || strings.Contains(item.Text, lastText)
		}) {
			t.Fatalf("mixed historical and current request %q leaked superseded claim: %+v err=%v", question, mixed, err)
		}
	}
	original, err := store.SearchExact(ctx, search.ExactQuery{Terms: []string{"128", "detail", "mira", "project"}, AppID: "editor.app", Domain: "blocked.example", TopK: 3, MaxRows: 48, MaxBytes: search.MaxIndexBytes})
	if err != nil || len(original.Hits) != 1 || original.Hits[0].SourceID != lastID {
		t.Fatalf("original source was lost from search: %+v err=%v", original, err)
	}
}

func TestDirectEntityBudgetFallbackHonorsDateScope(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old := "Mira approved the old parser."
	current := "Mira requested the new parser retest."
	putDatedLibraryFact(t, store, now.AddDate(0, 0, -7), old)
	putDatedLibraryFact(t, store, now.Add(-time.Minute), current)
	client := NewClient(directAlwaysBudgetStore{store})
	defer client.Close()
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "Who is Mira?", Scope: assistant.Scope{Start: now.Add(-time.Hour), End: now, Explicit: true}}
	result, handled, err := client.directEntitySummary(ctx, plan)
	if err != nil || !handled || !result.CoverageLimited {
		t.Fatalf("dated fallback failed: %+v handled=%t err=%v", result, handled, err)
	}
	var text strings.Builder
	for _, source := range result.Sources {
		text.WriteString(source.Text)
	}
	if strings.Contains(text.String(), old) || !strings.Contains(text.String(), current) {
		t.Fatalf("dated fallback used wrong evidence: %q", text.String())
	}
}

func TestDirectInferredFallbackDatesSurvivingSupport(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old := putDatedLibraryFact(t, store, now.AddDate(0, 0, -7), "Mira supported the old plan.")
	current := putDatedLibraryFact(t, store, now.Add(-time.Minute), "Mira supported the current plan.")
	entities, err := store.FindInferredKnowledge(ctx, "Mira")
	if err != nil || len(entities) != 1 {
		t.Fatal(entities, err)
	}
	entities[0].Facts = []knowledge.Fact{{ID: "combined", Text: "Mira supported a plan.", State: knowledge.Confirmed, Sources: []knowledge.Source{{ID: current.ContentID()}, {ID: old.ContentID()}}}}
	client := NewClient(directMultiSourceStore{Store: store, entity: entities[0]})
	defer client.Close()
	plan := assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Scope: assistant.Scope{Start: now.Add(-time.Hour), End: now, Explicit: true}}
	got, incomplete, err := client.directInferredFallback(ctx, plan, map[string]bool{current.ContentID(): true})
	if err != nil || incomplete || len(got) != 0 {
		t.Fatalf("dated claim survived on out-of-range support: %+v limited=%t err=%v", got, incomplete, err)
	}
}

func TestTopicCorrectionWithholdsIndependentContradictorySourceAndFollowup(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	old, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns project Aurora.", now)
	other, err := capture.SanitizeObservation("editor.app", "work.example", "Mira owns the Aurora project and leads delivery.", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, other, now); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: other.ContentID(), ModelKey: enrich.ModelKey("direct-entity-correction"), End: len(other.Text()), Next: len(other.Text()), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: other.Text(), SourceID: other.ContentID()}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, entity.Facts[0].ID, "Mira no longer owns project Aurora."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	plan := assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns the Aurora project for Mira?", Terms: []string{"aurora", "mira", "project"}, MatchOnly: true}
	got, err := c.RetrievePlan(ctx, plan)
	if err != nil || !got.Diagnosis.LibraryRecallLimited {
		t.Fatalf("missing coverage warning: %+v, %v", got, err)
	}
	for _, item := range got.Evidence {
		if item.SourceID == old || item.SourceID == other.ContentID() || strings.Contains(item.Text, other.Text()) {
			t.Fatalf("contradictory source escaped: %+v", item)
		}
	}
	if !slices.ContainsFunc(got.Evidence, func(e assistant.Evidence) bool {
		return strings.Contains(e.Text, "Mira no longer owns project Aurora.")
	}) {
		t.Fatalf("correction missing: %+v", got)
	}
	followup, err := c.RetrieveSources(ctx, plan, []string{other.ContentID()})
	if err != nil || slices.ContainsFunc(followup.Evidence, func(e assistant.Evidence) bool { return e.SourceID == other.ContentID() }) {
		t.Fatalf("followup replayed contradictory source: %+v, %v", followup, err)
	}
	historical := plan
	historical.Question = "What did I read today about Mira and Aurora?"
	prior, err := c.RetrievePlan(ctx, historical)
	if err != nil || !slices.ContainsFunc(prior.Evidence, func(e assistant.Evidence) bool { return e.SourceID == old || e.SourceID == other.ContentID() }) {
		t.Fatalf("historical originals missing: %+v, %v", prior, err)
	}
}

func TestDirectEntityRecoveryDoesNotReviveDismissedSubjectClaims(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	var lastID, lastText string
	for i := 0; i <= knowledge.MaxFacts; i++ {
		text := fmt.Sprintf("Mira owns the project detail %03d.", i)
		o, err := capture.SanitizeObservation("editor.app", "work.example", text, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutObservationAt(ctx, o, now); err != nil {
			t.Fatal(err)
		}
		chunk := enrich.Chunk{SourceID: o.ContentID(), ModelKey: enrich.ModelKey("dismissed-overflow"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: text, SourceID: o.ContentID()}}}
		if err := store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
		lastID, lastText = o.ContentID(), text
	}
	id := enrich.EntityID(knowledge.Person, "Mira", "editor.app", "work.example")
	// A different matching context can have no remaining facts at all after a
	// dismissal. It must still participate in the authority check.
	otherText := "Mira owns the same project."
	other, err := capture.SanitizeObservation("editor.app", "other.example", otherText, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, other, now); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: other.ContentID(), ModelKey: enrich.ModelKey("dismissed-overflow"), End: len(otherText), Next: len(otherText), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: otherText, SourceID: other.ContentID()}}}); err != nil {
		t.Fatal(err)
	}
	otherID := enrich.EntityID(knowledge.Person, "Mira", "editor.app", "other.example")
	if err := store.DismissInferredFact(ctx, otherID, enrich.FactID(other.ContentID(), otherText)); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	prior, err := c.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !prior.CoverageLimited || !prior.Answer.InsufficientEvidence || len(prior.Sources) != 0 {
		t.Fatalf("empty dismissed identity was omitted from authority: %+v err=%v", prior, err)
	}
	if err := store.DismissInferredFact(ctx, id, enrich.FactID(lastID, lastText)); err != nil {
		t.Fatal(err)
	}
	result, err := c.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !result.CoverageLimited || !result.Answer.InsufficientEvidence || len(result.Sources) != 0 {
		t.Fatalf("dismissed subject was revived via another fact: %+v err=%v", result, err)
	}
	topic, err := c.RetrievePlan(ctx, assistant.Plan{Kind: assistant.KindLookup, Question: "Who owns Mira's project?", Terms: []string{"mira"}, MatchOnly: true})
	if err != nil || !topic.Diagnosis.LibraryRecallLimited || len(topic.Evidence) != 0 {
		t.Fatalf("topic lookup revived a dismissed claim via another source: %+v err=%v", topic, err)
	}
}

func TestDirectEntityDoesNotReviveDismissedClaimFromAnotherSource(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	firstID, _ := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns the Orion project.", now)
	otherText := "Mira owns Orion project delivery."
	other, err := capture.SanitizeObservation("editor.app", "work.example", otherText, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, other, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: other.ContentID(), ModelKey: enrich.ModelKey("direct-entity-correction"), End: len(otherText), Next: len(otherText), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: otherText, SourceID: other.ContentID()}}}); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Person, "Mira", "editor.app", "work.example")
	c := NewClient(store)
	defer c.Close()
	before, err := c.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || before.Answer.InsufficientEvidence || before.Publication == nil || !before.Publication.Publish(func() {}) {
		t.Fatalf("initial identity answer lacked a current publication guard: %+v err=%v", before, err)
	}
	if err := store.DismissInferredFact(ctx, id, enrich.FactID(other.ContentID(), otherText)); err != nil {
		t.Fatal(err)
	}
	if before.Publication.Publish(func() {}) {
		t.Fatal("dismissal failed to invalidate a previously read identity answer")
	}
	answer, err := c.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !answer.Answer.InsufficientEvidence || len(answer.Sources) != 0 || strings.Contains(answer.Answer.Text, "Mira owns") {
		t.Fatalf("another source revived a dismissed claim: %+v err=%v", answer, err)
	}
	original, err := store.SearchExact(ctx, search.ExactQuery{Terms: []string{"mira", "orion"}, TopK: 3, MaxRows: 48, MaxBytes: search.MaxIndexBytes})
	if err != nil || !slices.ContainsFunc(original.Hits, func(hit search.IndexHit) bool { return hit.SourceID == firstID }) {
		t.Fatalf("original source disappeared from Search: %+v err=%v", original, err)
	}
}

func TestDirectEntityChecksDismissedIdentityAcrossContexts(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	keptID, _ := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns the Orion project.", now)
	text := "Mira owns Orion project delivery."
	other, err := capture.SanitizeObservation("editor.app", "other.example", text, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, other, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: other.ContentID(), ModelKey: enrich.ModelKey("direct-entity-correction"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Person, Name: "Mira", Fact: text, SourceID: other.ContentID()}}}); err != nil {
		t.Fatal(err)
	}
	otherID := enrich.EntityID(knowledge.Person, "Mira", "editor.app", "other.example")
	if err := store.DismissInferredFact(ctx, otherID, enrich.FactID(other.ContentID(), text)); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	answer, err := c.AskMemory(ctx, "What do you remember about Mira?")
	if err != nil || !answer.Answer.InsufficientEvidence || len(answer.Sources) != 0 {
		t.Fatalf("dismissed identity was omitted from authority: %+v err=%v", answer, err)
	}
	scoped, handled, err := c.AnswerDirect(ctx, assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "What do you remember about Mira?", AppIDs: []string{"editor.app"}, Domains: []string{"work.example"}})
	if err != nil || !handled || scoped.InsufficientEvidence || len(scoped.Sources) != 1 || scoped.Sources[0].SourceID != keptID {
		t.Fatalf("unrelated scoped source was lost: %+v handled=%t err=%v", scoped, handled, err)
	}
}

type blockingDirectIdentitySearch struct {
	*durable.Store
	started chan struct{}
	release chan struct{}
}

func (s *blockingDirectIdentitySearch) SearchExact(ctx context.Context, query search.ExactQuery) (search.ExactPage, error) {
	close(s.started)
	select {
	case <-s.release:
		return s.Store.SearchExact(ctx, query)
	case <-ctx.Done():
		return search.ExactPage{}, ctx.Err()
	}
}

func TestDirectEntityRejectsDismissalDuringSourceSearch(t *testing.T) {
	ctx := context.Background()
	_, store, now := todayTaskClient(t)
	_, entity := directEntityCorrectionSource(t, store, "Mira", "editor.app", "work.example", "Mira owns the Orion project.", now)
	blocking := &blockingDirectIdentitySearch{Store: store, started: make(chan struct{}), release: make(chan struct{})}
	c := NewClient(blocking)
	defer c.Close()
	type outcome struct {
		answer  assistant.DirectAnswer
		handled bool
		err     error
	}
	result := make(chan outcome, 1)
	go func() {
		answer, handled, err := c.AnswerDirect(ctx, assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "What do you remember about Mira?"})
		result <- outcome{answer, handled, err}
	}()
	select {
	case <-blocking.started:
	case <-time.After(15 * time.Second):
		close(blocking.release)
		t.Fatal("identity search did not start")
	}
	if err := store.DismissInferredFact(ctx, entity.ID, entity.Facts[0].ID); err != nil {
		close(blocking.release)
		t.Fatal(err)
	}
	close(blocking.release)
	select {
	case got := <-result:
		if !errors.Is(got.err, ErrMemoryChanging) || len(got.answer.Sources) != 0 {
			t.Fatalf("dismissal raced a stale identity answer: %+v", got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("identity search did not finish")
	}
}
