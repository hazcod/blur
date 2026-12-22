package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type periodRetriever struct {
	evidence  []Evidence
	diagnosis Diagnosis
}

func (r periodRetriever) Retrieve(context.Context, string) ([]Evidence, error) {
	return nil, errors.New("planned retrieval required")
}

func (r periodRetriever) RetrievePlan(context.Context, Plan) (Retrieval, error) {
	return Retrieval{Evidence: r.evidence, Diagnosis: r.diagnosis}, nil
}

// Nothing about the dinner was saved on the day the question named, so the
// evidence is from another day. The answer says so whether or not a model
// wrote the rest of it: a model reads the evidence, not the calendar.
func TestAnswerSaysWhenItsEvidenceIsNotFromTheNamedDay(t *testing.T) {
	id := strings.Repeat("a", 64)
	seen := time.Date(2026, 11, 11, 19, 5, 0, 0, time.UTC)
	evidence := []Evidence{{SourceID: id, AppID: "net.whatsapp.WhatsApp", AppName: "WhatsApp", Text: "Birthday dinner on Saturday 21 November.", CapturedAt: seen}}
	r := periodRetriever{evidence: evidence, diagnosis: Diagnosis{OutsidePeriod: "on Saturday 14 November"}}
	const question = "what about dinner on saturday"
	const note = "Nothing saved on Saturday 14 November matches. Showing matches from any time instead"

	quoted, err := NewService(r, nil, nil, 8192).Ask(context.Background(), question)
	if err != nil || !strings.HasPrefix(quoted.Answer.Text, note+":\n\n[1] ") {
		t.Fatalf("answer without a model = %q, %v", quoted.Answer.Text, err)
	}

	g := &testGenerator{answer: ModelAnswer{Text: "The birthday dinner is on Saturday 21 November.", SourceIDs: []string{id}}}
	written, err := NewService(r, g, testCounter{tokens: 1}, 8192).Ask(context.Background(), question)
	if want := note + ".\n\nThe birthday dinner is on Saturday 21 November."; err != nil || written.Answer.Text != want {
		t.Fatalf("answer with a model = %q, %v, want %q", written.Answer.Text, err, want)
	}

	// Evidence from the named day says nothing extra.
	plain, err := NewService(periodRetriever{evidence: evidence}, nil, nil, 8192).Ask(context.Background(), question)
	if err != nil || !strings.HasPrefix(plain.Answer.Text, "Saved passages:\n\n[1] ") {
		t.Fatalf("answer from the named day = %q, %v", plain.Answer.Text, err)
	}
}

// With no model, a question whose words match nothing is shown the latest of
// what the named time or app holds. Those passages are not matches, and the
// answer does not present them as if they were.
func TestAnswerSaysWhenItsPassagesAreNotMatches(t *testing.T) {
	id := strings.Repeat("b", 64)
	evidence := []Evidence{{SourceID: id, AppID: "com.tinyspeck.slackmacgap", AppName: "Slack", Text: "The deck is ready for review.", CapturedAt: time.Date(2026, 11, 15, 17, 7, 0, 0, time.UTC)}}
	r := periodRetriever{evidence: evidence, diagnosis: Diagnosis{TopicUnmatched: true}}
	answer, err := NewService(r, nil, nil, 8192).Ask(context.Background(), "anything about xylophones yesterday?")
	if want := "I found no match for your words. These are the latest saved passages from the time or app you named:\n\n[1] "; err != nil || !strings.HasPrefix(answer.Answer.Text, want) {
		t.Fatalf("answer = %q, %v", answer.Answer.Text, err)
	}
}

// "The dinner on Saturday" can be a dinner that is on Saturday. "What did we
// decide today" can only be about today.
func TestPeriodIsOwnActivity(t *testing.T) {
	for question, want := range map[string]bool{
		"What did we decide about Mira today?":       true,
		"what did samira send me on friday":          true,
		"what did you save about dinner yesterday":   true,
		"wat heb ik gisteren over de offerte gezien": true,
		"what about dinner on saturday":              false,
		"anything about dinner yesterday?":           false,
		"what did the plumber say on friday":         false,
		"what about my dentist appointment friday":   false,
	} {
		if got := PeriodIsOwnActivity(question); got != want {
			t.Errorf("%q = %t, want %t", question, got, want)
		}
	}
}
