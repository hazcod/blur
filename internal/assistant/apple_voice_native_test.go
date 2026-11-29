package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/model"
)

type appleVoiceNativeDiagnostic struct {
	model.LocalCompletion
	response  model.Response
	responses []model.Response
	request   model.Request
}

func (c *appleVoiceNativeDiagnostic) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	c.request = request
	response, err := c.LocalCompletion.Generate(ctx, request)
	c.response = response
	c.responses = append(c.responses, response)
	return response, err
}

func (c *appleVoiceNativeDiagnostic) AdaptiveInputByteLimit() int {
	if adaptive, ok := c.LocalCompletion.(interface{ AdaptiveInputByteLimit() int }); ok {
		return adaptive.AdaptiveInputByteLimit()
	}
	return 0
}

func TestAppleNativeSyntheticLongEvidenceUsesAvailableContext(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	generator, err := NewAppleGenerator()
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: generator.client}
	generator.client = diagnostic
	id := strings.Repeat("a", 64)
	text := strings.Repeat("Routine planning review completed. ", 220) + " Final decision: Mira owns the rollout."
	evidence := []Evidence{{SourceID: id, AppID: "com.example.synthetic", Text: text}}
	result, err := NewService(&testRetriever{evidence: evidence}, generator, generator, ContextTokenLimit).Ask(t.Context(), "Who owns the rollout in my saved planning notes?")
	t.Logf("synthetic long evidence: sent_bytes=%d input_tokens=%d truncated=%d", result.SentBytes, result.InputTokens, result.Truncated)
	if err != nil || result.Answer.InsufficientEvidence || len(result.Sources) != 1 || result.Sources[0].SourceID != id || !strings.Contains(diagnostic.request.User, "Final decision: Mira owns the rollout.") || !strings.Contains(strings.ToLower(result.Answer.Text), "mira") {
		t.Fatalf("native model did not receive and cite the long saved source: bytes=%d tokens=%d err=%v", result.SentBytes, result.InputTokens, err)
	}
}

// The artificial counter forces the constrained reduction path while the
// generator and all three model responses come from the real local helper.
func TestAppleNativeSyntheticCompactDocumentReduction(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	generator, err := NewAppleGenerator()
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: generator.client}
	generator.client = diagnostic
	r := &documentReducer{ctx: t.Context(), plan: Plan{Question: "Who owns the rollout and when is the deadline?"}, service: &Service{generator: generator, counter: constrainedDocumentCounter{pairTokens: 600}, contextLimit: PromptTemplateReserve + wholeDocumentMapOut + 300}}
	for i, detail := range []string{"Mira owns the rollout.", "The deadline is Friday."} {
		id := strings.Repeat(strconv.Itoa(i+1), 64)
		if err := r.pushAt(0, documentNode{input: documentInput{id: id, text: detail, origins: []string{id}}}); err != nil {
			t.Fatal(err)
		}
	}
	root, err := r.finish()
	if err != nil {
		for i, response := range diagnostic.responses {
			t.Logf("synthetic native response %d: %s", i+1, response.Text)
		}
		t.Fatalf("compact native reduction: %v", err)
	}
	text := strings.ToLower(root.input.text)
	if len(root.input.origins) != 2 || !strings.Contains(text, "mira") || !strings.Contains(text, "friday") {
		t.Fatalf("compact native reduction lost synthetic facts or source lineage: %q, origins=%d", root.input.text, len(root.input.origins))
	}
	t.Logf("compact native reduction retained both synthetic facts and %d sources in %d model calls", len(root.input.origins), r.requests)
}

func TestAppleNativeSyntheticWholePageUsesOriginalPartCitations(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	first, last := "The Polaris rollout owner is Mira. ", "The release deadline is Friday."
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	parts := []Evidence{
		{SourceID: strings.Repeat("1", 64), AppID: "com.example.synthetic", Text: first, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartCount: 2, TotalBytes: int64(len(first) + len(last)), End: int64(len(first))}},
		{SourceID: strings.Repeat("2", 64), AppID: "com.example.synthetic", Text: last, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 1, PartCount: 2, TotalBytes: int64(len(first) + len(last)), Start: int64(len(first)), End: int64(len(first) + len(last))}},
	}
	r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: map[string]Evidence{parts[0].SourceID: parts[0], parts[1].SourceID: parts[1]}}
	model, err := NewAppleGenerator()
	if err != nil {
		t.Fatal(err)
	}
	defer model.CloseIdleConnections()
	diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: model.client}
	model.client = diagnostic
	result, err := NewService(r, model, model, ContextTokenLimit).Ask(t.Context(), "Summarize the entire page about Polaris")
	if err != nil || result.Direct || result.Answer.InsufficientEvidence || len(result.Sources) != 2 || !strings.Contains(strings.ToLower(result.Answer.Text), "mira") || !strings.Contains(strings.ToLower(result.Answer.Text), "friday") {
		for i, response := range diagnostic.responses {
			t.Logf("synthetic response %d: %s", i+1, response.Text)
		}
		t.Fatalf("native whole-page answer lost facts or source parts: text=%q sources=%d err=%v", result.Answer.Text, len(result.Sources), err)
	}
}

func TestAppleNativeSyntheticLongGeneralQuestionUsesTokenBudget(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	generator, err := NewAppleGenerator()
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: generator.client}
	generator.client = diagnostic
	question := "Explain the following requirement in one sentence: " + strings.Repeat("bounded storage; ", 180)
	result, err := NewService(&testRetriever{}, generator, generator, 4096).AskWithHistoryMode(t.Context(), question, nil, "general")
	if err != nil || !result.General || result.Answer.Text == "" || diagnostic.request.User != strings.TrimSpace(question) || result.InputTokens+generalAnswerTokens+PromptTemplateReserve > 4096 {
		t.Fatalf("native model rejected a token-sized general question: question_bytes=%d input_tokens=%d err=%v", len(question), result.InputTokens, err)
	}
}

func TestAppleNativeSyntheticLongMemoryQuestionUsesTokenBudget(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	generator, err := NewAppleGenerator()
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: generator.client}
	generator.client = diagnostic
	id := strings.Repeat("b", 64)
	question := "Who owns the rollout in my saved planning notes? Context: " + strings.Repeat("launch ", 400)
	evidence := []Evidence{{SourceID: id, AppID: "com.example.synthetic", Text: "The rollout owner is Mira."}}
	result, err := NewService(&testRetriever{evidence: evidence}, generator, generator, 4096).Ask(t.Context(), question)
	if err != nil || result.Answer.InsufficientEvidence || len(result.Sources) != 1 || result.Sources[0].SourceID != id || !strings.Contains(strings.ToLower(result.Answer.Text), "mira") || result.InputTokens+MaxAnswerTokens+PromptTemplateReserve > 4096 {
		t.Fatalf("native model rejected a token-sized memory question: question_bytes=%d input_tokens=%d err=%v", len(question), result.InputTokens, err)
	}
}

func TestAppleNativeSyntheticFillerTranscript(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	apple, err := model.NewAppleSourceTransformer()
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: apple}
	g := &OllamaGenerator{client: diagnostic, schema: []byte(appleAnswerSchema)}
	evidence := transcriptEvidence(50)
	for i := range evidence {
		evidence[i].Text = "Um."
	}
	result, err := NewService(nil, g, g, ContextTokenLimit).SummarizeTranscript(t.Context(), evidence)
	for i, response := range diagnostic.responses {
		var answer ModelAnswer
		decoded := json.Unmarshal([]byte(response.Text), &answer) == nil
		seen := map[string]bool{}
		duplicates := 0
		for _, id := range answer.SourceIDs {
			if seen[id] {
				duplicates++
			}
			seen[id] = true
		}
		t.Logf("synthetic filler attempt=%d valid_json=%t insufficient=%t answer_bytes=%d citations=%d duplicates=%d", i+1, decoded, answer.InsufficientEvidence, len(answer.Text), len(answer.SourceIDs), duplicates)
	}
	gap := errors.Is(err, ErrSummaryInsufficientEvidence) || errors.Is(err, ErrSummaryInvalidResponse)
	if !gap || result.SentItems != 50 || result.Answer.Text != "" || len(result.Sources) != 0 || len(diagnostic.responses) > 2 || (errors.Is(err, ErrSummaryInvalidResponse) && result.GenerationIssue != GenerationInvalidResponse) {
		t.Fatalf("filler did not preserve an honest bounded failure prefix: sent=%d error=%v", result.SentItems, err)
	}
}
func (c *appleVoiceNativeDiagnostic) CountRequestTokens(ctx context.Context, request model.Request) (int, error) {
	return model.CountRequestInputTokens(ctx, c.LocalCompletion, request)
}
func (c *appleVoiceNativeDiagnostic) ContextTokenLimit(ctx context.Context) (int, error) {
	return model.CompletionContextLimit(ctx, c.LocalCompletion)
}

// Opt-in only: run a test binary beside a copy of the signed canonical helper.
// All source text below is synthetic; no capture or user memory is accessed.
func TestAppleNativeSyntheticVoiceQuestion(t *testing.T) {
	if os.Getenv("BLUR_TEST_APPLE_HELPER") == "" {
		t.Skip("requires the canonical helper beside the test binary")
	}
	for _, count := range []int{1, 4, 8} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			generator, err := NewAppleGenerator()
			if err != nil {
				t.Fatal(err)
			}
			diagnostic := &appleVoiceNativeDiagnostic{LocalCompletion: generator.client}
			generator.client = diagnostic
			evidence := make([]Evidence, count)
			for i := range evidence {
				id := fmt.Sprintf("%064x", i+1)
				evidence[i] = Evidence{AssociationUnverified: true, SourceID: id, AppID: "sh.blur.meetings", AppName: "Voice notes", Domain: id + ".meeting.local", Text: "The video explains TCP congestion control. A sender increases its congestion window until packet loss or explicit congestion notification indicates congestion, then reduces its sending rate. Slow start grows the window quickly; congestion avoidance grows it more cautiously.", CapturedAt: time.Date(2026, 11, 14, 10, i, 0, 0, time.UTC)}
			}
			result, err := NewService(&testRetriever{evidence: evidence}, generator, generator, ContextTokenLimit).Ask(t.Context(), "What was my youtube video about?")
			var object map[string]json.RawMessage
			validJSON := json.Unmarshal([]byte(diagnostic.response.Text), &object) == nil
			keys := make([]string, 0, len(object))
			for key := range object {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			t.Logf("sources=%d json=%t keys=%v bytes=%d input_tokens=%d direct=%t issue=%s error=%v", count, validJSON, keys, len(diagnostic.response.Text), result.InputTokens, result.Direct, result.GenerationIssue, err)
			if err != nil || result.Direct || result.GenerationIssue != "" || result.Answer.InsufficientEvidence || len(result.Sources) == 0 || !strings.Contains(strings.ToLower(result.Answer.Text), "congestion") {
				t.Fatal("native grounded voice answer did not retain valid evidence attribution")
			}
		})
	}
}
