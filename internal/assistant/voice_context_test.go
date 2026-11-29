package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func voiceFragments() []Evidence {
	return []Evidence{
		{SourceID: strings.Repeat("a", 64), AppID: "sh.blur.meetings", AppName: "Voice transcript (system)", Text: "TCP congestion", AssociationUnverified: true},
		{SourceID: strings.Repeat("b", 64), AppID: "sh.blur.meetings", AppName: "Voice transcript (system)", Text: "control reduces packet loss.", AssociationUnverified: true},
	}
}

func TestVoiceCandidatePackingKeepsAssociationUnverified(t *testing.T) {
	packed, err := PackContext("What was my YouTube video about?", voiceFragments())
	if err != nil {
		t.Fatal(err)
	}
	var payload contextPayload
	if err := json.Unmarshal([]byte(packed.User), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Evidence) != 2 || !payload.Evidence[0].AssociationUnverified || !payload.Evidence[1].AssociationUnverified || !strings.Contains(packed.System, "not verified") || !strings.Contains(packed.System, "merely mentioned") {
		t.Fatal("voice selection falsely established website/video identity or user activity")
	}
}

func TestVoiceFallbackJoinsSequentialWordsWithoutBrowserNoise(t *testing.T) {
	evidence := voiceFragments()
	result, err := quotedEvidenceAnswer("What was my YouTube video about?", Plan{Kind: KindLookup}, evidence, Diagnosis{VoiceAssociationUnverified: true}, ContextTokenLimit)
	if err != nil || !result.CoverageLimited || len(result.Sources) != 2 || len(result.Answer.SourceIDs) != 2 || !strings.Contains(result.Answer.Text, "TCP congestion control reduces packet loss.") || strings.Contains(result.Answer.Text, "[1]") || strings.Contains(result.Answer.Text, "Matching saved memory") || !strings.Contains(result.Answer.Text, "can’t verify") {
		t.Fatal("voice fallback did not preserve a coherent genuine transcript", err)
	}
	result, err = invalidGeneratedEvidence(t.Context(), "What was my YouTube video about?", Plan{Kind: KindLookup}, evidence, Retrieval{Diagnosis: Diagnosis{VoiceAssociationUnverified: true}}, PersonalContext{}, ContextTokenLimit, PackedContext{SourceIDs: []string{evidence[0].SourceID, evidence[1].SourceID}}, 100)
	if err != nil || result.GenerationIssue != GenerationInvalidResponse || !strings.Contains(result.Answer.Text, "model answer could not be verified") || strings.Contains(result.Answer.Text, "Saved passages are shown below") || strings.Contains(result.Answer.Text, "Saved answers are shown below") {
		t.Fatal("invalid model fallback retained redundant copy or lost uncertainty", err)
	}
}

func TestVoiceManualNoteContextDoesNotPresentTypingAsSpeech(t *testing.T) {
	evidence := []Evidence{{SourceID: strings.Repeat("c", 64), AppID: "sh.blur.meetings", AppName: "Meeting manual note: Quasar planning", Domain: "quasar.meeting.local", Text: "The rollout owner is Mira."}}
	packed, err := PackContext("What was said in the Quasar meeting?", evidence)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(packed.System, "manual") || !strings.Contains(packed.System, "speech") {
		t.Fatal("model was not told to distinguish typed meeting notes from speech")
	}
}

func TestVoiceLookupBalancesLongEvidenceForOfflineAndModel(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	evidence := []Evidence{
		{SourceID: first, AppID: "sh.blur.meetings", AppName: "Meeting transcript: Quasar", Domain: "one.meeting.local", Text: strings.Repeat("Recorded planning discussion. ", 300)},
		{SourceID: second, AppID: "sh.blur.meetings", AppName: "Meeting manual note: Quasar", Domain: "two.meeting.local", Text: "The typed owner is Mira."},
	}
	diagnosis := Diagnosis{VoiceRequested: true}
	quoted, err := quotedEvidenceAnswer("What did we discuss in the meeting about Quasar?", Plan{Kind: KindLookup}, evidence, diagnosis, ContextTokenLimit)
	if err != nil || len(quoted.Sources) != 2 || !quoted.CoverageLimited {
		t.Fatalf("long transcript hid another saved voice source offline: %+v err=%v", quoted, err)
	}
	generator := &testGenerator{answer: ModelAnswer{Text: "The saved meeting discusses planning.", SourceIDs: []string{first}}}
	retriever := taskTargetRetriever{retrieval: Retrieval{Evidence: evidence, Diagnosis: diagnosis}}
	answer, err := NewService(retriever, generator, testCounter{tokens: 1}, ContextTokenLimit).Ask(context.Background(), "What did we discuss in the meeting about Quasar?")
	if err != nil || answer.Plan.Kind != KindLookup || !strings.Contains(generator.packed.User, "The typed owner is Mira.") || !strings.Contains(generator.packed.System, "manual note") {
		t.Fatalf("long transcript hid the manual note from the model: %+v err=%v", answer, err)
	}
}
