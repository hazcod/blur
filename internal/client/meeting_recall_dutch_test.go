package client

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/intent"
)

func TestDutchMeetingQuestionsRecallAuthenticatedArchivedSpeech(t *testing.T) {
	c, store, ids, _ := voiceArchiveFixture(t)
	_, titleOnly := appendArchiveVoice(t, store, "dutch-titled", "Project Polaris", c.AskTime().Add(-48*time.Hour), []string{"Mira owns the rollout and Friday is the deadline."})
	for _, question := range []string{
		"Wat hebben we besproken in de vergadering over Cobalt?",
		"Wat hebben we gezegd in de opname over Cobalt?",
		"Wat hebben we besproken tijdens ons overleg over Cobalt?",
		"Wat is er gezegd in onze vergadering over Cobalt?",
		"Wat zijn de besluiten van onze vergadering over Cobalt?",
		"Wat is de samenvatting van onze vergadering over Cobalt?",
	} {
		t.Run(question, func(t *testing.T) {
			plan, err := assistant.PlanQuestion(question, c.AskTime(), nil)
			if err != nil || !asksRecordedContent(plan) || !asksAboutSavedRecording(plan) {
				t.Fatalf("question did not select saved recording: plan=%+v topics=%v err=%v", plan, voiceRecallTopics(plan), err)
			}
			topics := voiceRecallTopics(plan)
			if len(topics) != 1 || !topics["cobalt"] {
				t.Fatalf("request words polluted the recording topic: %v", topics)
			}
			answer, err := c.AskMemory(context.Background(), question)
			if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != ids["older"] || answer.Sources[0].AssociationUnverified || !strings.Contains(answer.Sources[0].Text, "indigo") {
				t.Fatalf("archived speech missing or unverified: %+v err=%v", answer, err)
			}
		})
	}
	answer, err := c.AskMemory(context.Background(), "Wat hebben we besproken in de vergadering over Polaris?")
	if err != nil || len(answer.Sources) != 1 || answer.Sources[0].SourceID != titleOnly[0] || !strings.Contains(answer.Sources[0].Text, "Mira") {
		t.Fatalf("Dutch title-only question missed its recording: %+v err=%v", answer, err)
	}
	input := "Wat hebben we besproken in de vergadering over Cobalt"
	entry, err := c.ResolveEntry(context.Background(), input, EntryState{}, "UTC")
	if err != nil || entry.Action.Kind != intent.Ask || entry.Action.Text != input || entry.Draft != nil {
		t.Fatalf("Dutch question without punctuation was not routed as a read: %+v err=%v", entry, err)
	}
}

func TestDutchMeetingScheduleQuestionDoesNotSelectRecordedContent(t *testing.T) {
	plan, err := assistant.PlanQuestion("Wanneer is mijn volgende vergadering?", time.Now(), nil)
	if err != nil || asksRecordedContent(plan) {
		t.Fatalf("schedule question selected recorded content: %+v err=%v", plan, err)
	}
}

func TestDutchMeetingQuestionNativeSyntheticApple(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	c, store, _, _ := voiceArchiveFixture(t)
	_, sources := appendArchiveVoice(t, store, "dutch-native", "Project Polaris", c.AskTime().Add(-48*time.Hour), []string{"Mira owns the rollout and Friday is the deadline."})
	model, err := assistant.NewAppleGenerator()
	if err != nil {
		t.Fatal(err)
	}
	defer model.CloseIdleConnections()
	answer, err := assistant.NewService(c, model, model, assistant.ContextTokenLimit).Ask(t.Context(), "Wat hebben we besproken in de vergadering over Polaris?")
	if err != nil || answer.Direct || answer.Answer.InsufficientEvidence || answer.GenerationIssue != "" || len(answer.Sources) != 1 || answer.Sources[0].SourceID != sources[0] || !strings.Contains(strings.ToLower(answer.Answer.Text), "mira") {
		t.Fatalf("native Dutch answer lost its genuine speech evidence: %+v err=%v", answer, err)
	}
}
