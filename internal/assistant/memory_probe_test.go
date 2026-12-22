package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var probeApps = []KnownApp{{ID: "com.tinyspeck.slackmacgap", Name: "Slack", Aliases: []string{"slack"}}}

// A question that asks whether there is "anything about" a subject is looked
// up in saved memory before it is treated as general knowledge. A plain
// request for general help is not.
func TestMemoryProbeCoversAnythingAbout(t *testing.T) {
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		question string
		term     string
		app      bool
	}{
		{"anything about the retest in slack", "retest", true},
		{"is there anything about the retest in slack", "retest", true},
		{"is there anything about the orfit retest", "retest", false},
		{"is there anything on the orfit retest scope", "retest", false},
		{"got anything about the orfit retest scope", "retest", false},
		{"is er iets over de orfit retest", "retest", false},
	} {
		plan, err := PlanQuestion(tc.question, now, probeApps)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Kind == KindGeneral {
			candidate, ok := memoryLookupCandidate(plan, probeApps)
			if !ok {
				t.Errorf("%q is not looked up in memory", tc.question)
				continue
			}
			if !candidate.MatchOnly {
				t.Errorf("%q could be answered with unrelated sources", tc.question)
			}
			plan = candidate
		}
		if plan.Kind != KindLookup || !slices.Contains(plan.Terms, tc.term) || (len(plan.AppIDs) == 1) != tc.app {
			t.Errorf("%q: kind=%d terms=%v apps=%v", tc.question, plan.Kind, plan.Terms, plan.AppNames)
		}
		for _, word := range []string{"anything", "there", "iets", "slack", "got", "over", "about"} {
			if slices.Contains(plan.Terms, word) {
				t.Errorf("%q searches for %q: %v", tc.question, word, plan.Terms)
			}
		}
	}
	for _, question := range []string{
		"convert five miles into kilometres please",
		"write a slack message to dima about the retest",
		"export every channel in slack as csv",
		"give a short definition of a compiler",
	} {
		plan, err := PlanQuestion(question, now, probeApps)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Kind != KindGeneral {
			t.Errorf("%q is planned as kind %d, want a general question", question, plan.Kind)
			continue
		}
		if _, ok := memoryLookupCandidate(plan, probeApps); ok {
			t.Errorf("%q is looked up in memory before a model answers it", question)
		}
	}
}

// With no model, nothing can answer a general question. Saved memory is all
// Blur can look in, so it looks, instead of asking for a model: the Ask page
// promises matching passages without one.
func TestAskWithoutAModelSearchesMemoryForAnyQuestion(t *testing.T) {
	const question = "convert five miles into kilometres please"
	id := strings.Repeat("a", 64)
	found := &planTestRetriever{retrieval: Retrieval{Evidence: []Evidence{{SourceID: id, AppID: "com.apple.Notes", AppName: "Notes", Text: "Five miles is about eight kilometres.", CapturedAt: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)}}}}
	got, err := NewService(found, nil, nil, 8192).Ask(context.Background(), question)
	if err != nil || got.Answer.InsufficientEvidence || len(got.Sources) != 1 || !strings.Contains(got.Answer.Text, "Five miles is about eight kilometres.") {
		t.Fatalf("answer = %q sources=%d err=%v", got.Answer.Text, len(got.Sources), err)
	}
	if found.got.Kind != KindLookup || !found.got.MatchOnly || !slices.Contains(found.got.Terms, "miles") {
		t.Fatalf("memory was searched with %+v", found.got)
	}

	empty := &planTestRetriever{}
	got, err = NewService(empty, nil, nil, 8192).Ask(context.Background(), question)
	if want := EmptyAnswerText(empty.got, Diagnosis{}) + " " + beyondMemoryCopy; err != nil || !got.Answer.InsufficientEvidence || got.Answer.Text != want || !strings.Contains(want, "find that in your memory") {
		t.Fatalf("nothing-found answer = %q, %v, want %q", got.Answer.Text, err, want)
	}

	// A request to write or explain something is not a search.
	if _, err := NewService(&planTestRetriever{}, nil, nil, 8192).Ask(context.Background(), "explain how a compiler optimizes loops"); !errors.Is(err, ErrAskUnavailable) {
		t.Fatalf("creation request without a model: %v", err)
	}
}

// With a model, the same question is still a general one: memory is not
// searched for it and nothing saved is sent.
func TestAskWithAModelKeepsAGeneralQuestionGeneral(t *testing.T) {
	r := &countingPlanRetriever{planTestRetriever: planTestRetriever{retrieval: Retrieval{Evidence: []Evidence{{SourceID: strings.Repeat("a", 64), Text: "Five miles is about eight kilometres."}}}}}
	g := &testGeneralGenerator{answer: "About 8 km."}
	got, err := NewService(r, g, testCounter{tokens: 10}, 8192).Ask(context.Background(), "convert five miles into kilometres please")
	if err != nil || !got.General || got.Answer.Text != "About 8 km." || g.calls != 1 || r.searches != 0 || got.SentItems != 0 || len(got.Sources) != 0 {
		t.Fatalf("general question: %+v err=%v searches=%d", got, err, r.searches)
	}
}

type countingPlanRetriever struct {
	planTestRetriever
	searches int
}

func (r *countingPlanRetriever) RetrievePlan(ctx context.Context, p Plan) (Retrieval, error) {
	r.searches++
	return r.planTestRetriever.RetrievePlan(ctx, p)
}

// Naming one of the person's apps does not settle what a question is about:
// "retest scope from dima in slack" asks what was seen there, "export every
// channel in slack as csv" asks a model how. With a model, memory answers only
// when a saved source matches every word; a partial match leaves the question
// general, and nothing saved is sent.
func TestAskConfirmsAnAppNamedQuestionWithAFullMatch(t *testing.T) {
	id := strings.Repeat("a", 64)
	seen := time.Date(2026, 11, 15, 14, 47, 0, 0, time.UTC)
	full := Evidence{SourceID: id, AppID: "com.tinyspeck.slackmacgap", AppName: "Slack", Text: "Dima: I will send the retest scope tomorrow.", CapturedAt: seen}
	partial := Evidence{SourceID: id, AppID: "com.tinyspeck.slackmacgap", AppName: "Slack", Text: "Channels # general # random", CapturedAt: seen, TermsRelaxed: true}

	r := &countingPlanRetriever{planTestRetriever: planTestRetriever{apps: probeApps, retrieval: Retrieval{Evidence: []Evidence{full}}}}
	g := &testGeneralGenerator{testGenerator: testGenerator{answer: ModelAnswer{Text: "Dima sends the scope tomorrow.", SourceIDs: []string{id}}}, answer: "A general answer."}
	got, err := NewService(r, g, testCounter{tokens: 10}, 8192).Ask(context.Background(), "retest scope from dima in slack")
	if err != nil || got.General || got.Answer.Text != "Dima sends the scope tomorrow." || r.searches == 0 || g.calls != 0 || len(got.Sources) != 1 {
		t.Fatalf("full match: %+v err=%v searches=%d", got.Answer, err, r.searches)
	}
	if r.got.Kind != KindLookup || !r.got.MatchOnly || len(r.got.AppIDs) != 1 || !slices.Contains(r.got.Terms, "retest") || slices.Contains(r.got.Terms, "slack") {
		t.Fatalf("memory was searched with %+v", r.got)
	}

	r = &countingPlanRetriever{planTestRetriever: planTestRetriever{apps: probeApps, retrieval: Retrieval{Evidence: []Evidence{partial}}}}
	g = &testGeneralGenerator{answer: "Use the workspace export."}
	got, err = NewService(r, g, testCounter{tokens: 10}, 8192).Ask(context.Background(), "export every channel in slack as csv")
	if err != nil || !got.General || got.Answer.Text != "Use the workspace export." || g.calls != 1 || g.testGenerator.calls != 0 || got.SentItems != 0 || len(got.Sources) != 0 {
		t.Fatalf("partial match: %+v err=%v", got, err)
	}

	// Without a model the closest saved passages are all there is to show.
	r = &countingPlanRetriever{planTestRetriever: planTestRetriever{apps: probeApps, retrieval: Retrieval{Evidence: []Evidence{partial}}}}
	got, err = NewService(r, nil, nil, 8192).Ask(context.Background(), "export every channel in slack as csv")
	if err != nil || got.General || len(got.Sources) != 1 || !strings.Contains(got.Answer.Text, "Channels # general") {
		t.Fatalf("no model: %+v err=%v", got.Answer, err)
	}
}
