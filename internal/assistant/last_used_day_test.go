package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type lastUsedRetriever struct {
	evidence []Evidence
	day      time.Time
}

func (r lastUsedRetriever) Retrieve(context.Context, string) ([]Evidence, error) {
	return nil, errors.New("planned retrieval required")
}

func (r lastUsedRetriever) RetrievePlan(context.Context, Plan) (Retrieval, error) {
	return Retrieval{Evidence: r.evidence, Diagnosis: Diagnosis{AppKnown: true, LastUsedDay: r.day}}, nil
}

// Terminal was not used today, so the evidence is from the last day it was
// used. The answer says so whether or not a model wrote the rest of it.
func TestAnswerSaysWhichDayAnAppWasLastUsed(t *testing.T) {
	id := strings.Repeat("a", 64)
	day := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	r := lastUsedRetriever{day: day, evidence: []Evidence{{SourceID: id, AppID: "com.apple.Terminal", AppName: "Terminal", Text: "make release", CapturedAt: day.Add(15 * time.Hour)}}}
	const question = "what did I do in the terminal"

	quoted, err := NewService(r, nil, nil, 8192).Ask(context.Background(), question)
	if err != nil || !strings.HasPrefix(quoted.Answer.Text, "Nothing saved from Terminal today. The last time was Thursday 12 November:\n\n[1] ") {
		t.Fatalf("answer without a model = %q, %v", quoted.Answer.Text, err)
	}

	g := &testGenerator{answer: ModelAnswer{Text: "You built a release.", SourceIDs: []string{id}}}
	written, err := NewService(r, g, testCounter{tokens: 1}, 8192).Ask(context.Background(), question)
	if want := "Nothing saved from Terminal today. The last time was Thursday 12 November.\n\nYou built a release."; err != nil || written.Answer.Text != want {
		t.Fatalf("answer with a model = %q, %v, want %q", written.Answer.Text, err, want)
	}
}
