package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/model"
)

type adaptiveTokenCounter struct {
	counts        int
	bytesPerToken int
}

func (c *adaptiveTokenCounter) CountInputTokens(_ context.Context, system, user string) (int, error) {
	c.counts++
	return (len(system)+len(user)+c.bytesPerToken-1)/c.bytesPerToken + 128, nil
}
func (*adaptiveTokenCounter) ContextTokenLimit(context.Context) (int, error) { return 8192, nil }
func (*adaptiveTokenCounter) MemoryInputByteLimit() int                      { return 32 << 10 }

func TestAdaptiveMemoryUsesAvailableNativeTokensForLongSource(t *testing.T) {
	id := strings.Repeat("a", 64)
	text := strings.Repeat("A saved planning detail. ", 400) + "Final saved fact: Mira owns the rollout."
	retriever := &testRetriever{evidence: []Evidence{{SourceID: id, Text: text}}}
	generator := &testGenerator{answer: ModelAnswer{Text: "Mira owns the rollout.", SourceIDs: []string{id}}}
	counter := &adaptiveTokenCounter{bytesPerToken: 4}
	result, err := NewService(retriever, generator, counter, ContextTokenLimit).Ask(context.Background(), "Summarize my saved planning notes.")
	if err != nil || generator.calls != 1 || !strings.Contains(generator.packed.User, "Final saved fact: Mira owns the rollout.") || result.InputTokens+MaxAnswerTokens+PromptTemplateReserve > ContextTokenLimit || result.Truncated != 0 {
		t.Fatalf("native token space did not preserve the long source: bytes=%d tokens=%d truncated=%d calls=%d err=%v", generator.packed.InputBytes, result.InputTokens, result.Truncated, generator.calls, err)
	}
}

type adaptiveSmallContextCounter struct{ adaptiveTokenCounter }

func (*adaptiveSmallContextCounter) ContextTokenLimit(context.Context) (int, error) { return 4096, nil }

func TestAdaptiveMemoryAdmitsLongQuestionWhenNativeTokensFit(t *testing.T) {
	id := strings.Repeat("1", 64)
	question := "Summarize my planning notes about " + strings.Repeat("launch ", 400)
	retriever := &testRetriever{evidence: []Evidence{{SourceID: id, Text: "The rollout owner is Mira."}}}
	generator := &testGenerator{answer: ModelAnswer{Text: "Mira owns the rollout.", SourceIDs: []string{id}}}
	counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 4}}
	result, err := NewService(retriever, generator, counter, ContextTokenLimit).Ask(context.Background(), question)
	if err != nil || generator.calls != 1 || !strings.Contains(generator.packed.User, "Mira") || result.InputTokens+MaxAnswerTokens+PromptTemplateReserve > 4096 {
		t.Fatalf("long question was rejected despite native token capacity: calls=%d bytes=%d tokens=%d err=%v", generator.calls, generator.packed.InputBytes, result.InputTokens, err)
	}
}

func TestAdaptiveGeneralAdmitsLongQuestionWhenNativeTokensFit(t *testing.T) {
	question := "Explain these design constraints: " + strings.Repeat("bounded storage; ", 180)
	generator := &testGeneralGenerator{answer: "The design needs bounded storage."}
	counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 4}}
	result, err := NewService(&testRetriever{}, generator, counter, ContextTokenLimit).AskWithHistoryMode(context.Background(), question, nil, "general")
	if err != nil || !result.General || generator.calls != 1 || generator.input != strings.TrimSpace(question) || result.InputTokens+generalAnswerTokens+PromptTemplateReserve > 4096 {
		t.Fatalf("general question was rejected despite native token capacity: calls=%d tokens=%d err=%v", generator.calls, result.InputTokens, err)
	}
}

type adaptiveGeneralGenerator struct {
	testGeneralGenerator
	preparedUser string
}

func (g *adaptiveGeneralGenerator) GenerateGeneralPrompt(_ context.Context, _, user string, _ int) (string, error) {
	g.calls++
	g.preparedUser = user
	return "The revised explanation.", nil
}

func TestAdaptiveGeneralKeepsAdmittedConversationWhenTokensFit(t *testing.T) {
	question := "Rewrite the explanation with these constraints: " + strings.Repeat("be concise; ", 120)
	prior := strings.Repeat("Earlier general explanation. ", 80) + " PRIOR_END_MARKER"
	history := []Turn{
		{Question: "Private memory", Answer: "PRIVATE_CAPTURE_SENTINEL", Plan: Plan{Kind: KindLookup}},
		{Question: "Explain the design.", Answer: prior, General: true, Plan: Plan{Kind: KindGeneral}},
	}
	generator := &adaptiveGeneralGenerator{}
	counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 4}}
	result, err := NewService(&testRetriever{}, generator, counter, ContextTokenLimit).WithPersonalContext(true).AskWithHistoryMode(context.Background(), question, history, "general")
	if err != nil || !result.General || generator.calls != 1 || result.ConversationTurns != 1 || result.ConversationTruncated != 0 || !strings.Contains(generator.preparedUser, "PRIOR_END_MARKER") || strings.Contains(generator.preparedUser, "PRIVATE_CAPTURE_SENTINEL") || result.InputTokens+generalAnswerTokens+PromptTemplateReserve > 4096 {
		t.Fatalf("general context was clipped or crossed its privacy boundary: calls=%d turns=%d truncated=%d tokens=%d err=%v", generator.calls, result.ConversationTurns, result.ConversationTruncated, result.InputTokens, err)
	}
}

func TestAdaptiveMemoryRejectsLongQuestionWhenNativeTokensDoNotFit(t *testing.T) {
	id := strings.Repeat("2", 64)
	question := "Summarize my planning notes about " + strings.Repeat("launch ", 400)
	generator := &testGenerator{answer: ModelAnswer{Text: "A saved detail.", SourceIDs: []string{id}}}
	counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 1}}
	_, err := NewService(&testRetriever{evidence: []Evidence{{SourceID: id, Text: "Saved detail."}}}, generator, counter, ContextTokenLimit).Ask(context.Background(), question)
	if !errors.Is(err, ErrTokenBudget) || generator.calls != 0 {
		t.Fatalf("over-budget long question reached the model: calls=%d err=%v", generator.calls, err)
	}
}

func TestAdaptiveGeneralRejectsLongQuestionWhenNativeTokensDoNotFit(t *testing.T) {
	question := "Explain these design constraints: " + strings.Repeat("bounded storage; ", 180)
	generator := &testGeneralGenerator{answer: "An answer."}
	counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 1}}
	_, err := NewService(&testRetriever{}, generator, counter, ContextTokenLimit).AskWithHistoryMode(context.Background(), question, nil, "general")
	if !errors.Is(err, ErrTokenBudget) || generator.calls != 0 {
		t.Fatalf("over-budget general question reached the model: calls=%d err=%v", generator.calls, err)
	}
}

type nonAdaptiveTokenCounter struct{ counts int }

func (c *nonAdaptiveTokenCounter) CountInputTokens(_ context.Context, system, user string) (int, error) {
	c.counts++
	return (len(system) + len(user) + 3) / 4, nil
}

func TestNonAdaptiveProviderRetainsExistingEvidenceBound(t *testing.T) {
	id := strings.Repeat("f", 64)
	retriever := &testRetriever{evidence: []Evidence{{SourceID: id, Text: strings.Repeat("saved detail ", 1000) + "END_MARKER"}}}
	generator := &testGenerator{answer: ModelAnswer{Text: "A saved detail.", SourceIDs: []string{id}}}
	counter := &nonAdaptiveTokenCounter{}
	result, err := NewService(retriever, generator, counter, ContextTokenLimit).Ask(context.Background(), "Summarize my saved planning notes.")
	if err != nil || generator.calls != 1 || counter.counts != 1 || result.Truncated == 0 || strings.Contains(generator.packed.User, "END_MARKER") {
		t.Fatalf("non-adaptive provider changed admission: calls=%d counts=%d truncated=%d err=%v", generator.calls, counter.counts, result.Truncated, err)
	}
}

func TestAdaptiveShortRequestsDoNotProbeAdditionalBudgets(t *testing.T) {
	id := strings.Repeat("3", 64)
	counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 4}}
	generator := &testGenerator{answer: ModelAnswer{Text: "Mira owns the rollout.", SourceIDs: []string{id}}}
	_, err := NewService(&testRetriever{evidence: []Evidence{{SourceID: id, Text: "Mira owns the rollout."}}}, generator, counter, ContextTokenLimit).Ask(context.Background(), "Summarize my planning note.")
	if err != nil || counter.counts != 1 || generator.calls != 1 {
		t.Fatalf("short memory request did extra work: counts=%d generations=%d err=%v", counter.counts, generator.calls, err)
	}
	counter.counts = 0
	general := &testGeneralGenerator{answer: "A concise explanation."}
	_, err = NewService(&testRetriever{}, general, counter, ContextTokenLimit).AskWithHistoryMode(context.Background(), "Explain DNS.", nil, "general")
	if err != nil || counter.counts != 1 || general.calls != 1 {
		t.Fatalf("short general request did extra work: counts=%d generations=%d err=%v", counter.counts, general.calls, err)
	}
}

func TestAdaptiveTranscriptUsesAvailableNativeTokensForConsecutiveSegments(t *testing.T) {
	evidence := transcriptEvidence(10)
	for i := range evidence {
		evidence[i].Text = strings.Repeat("The recorded explanation continues. ", 32) + fmt.Sprintf("Fragment %d end.", i)
	}
	generator := &testGenerator{answer: ModelAnswer{Text: "A recorded explanation.", SourceIDs: []string{evidence[0].SourceID}}}
	counter := &adaptiveTokenCounter{bytesPerToken: 4}
	result, err := NewService(nil, generator, counter, ContextTokenLimit).SummarizeTranscript(context.Background(), evidence)
	if err != nil || result.SentItems != len(evidence) || result.Omitted != 0 || result.Truncated != 0 || !strings.Contains(generator.packed.User, "Fragment 9 end.") || result.InputTokens+MaxAnswerTokens+PromptTemplateReserve > ContextTokenLimit {
		t.Fatalf("native token space did not preserve transcript: sent=%d omitted=%d truncated=%d tokens=%d err=%v", result.SentItems, result.Omitted, result.Truncated, result.InputTokens, err)
	}
}

func TestAdaptiveMemoryNeverExceedsActualTokenBudget(t *testing.T) {
	id := strings.Repeat("b", 64)
	retriever := &testRetriever{evidence: []Evidence{{SourceID: id, Text: strings.Repeat("expensive ", 3000)}}}
	generator := &testGenerator{answer: ModelAnswer{Text: "A saved detail.", SourceIDs: []string{id}}}
	counter := &adaptiveTokenCounter{bytesPerToken: 1}
	result, err := NewService(retriever, generator, counter, ContextTokenLimit).Ask(context.Background(), "Summarize my saved planning notes.")
	if err != nil || generator.calls != 1 || result.InputTokens+MaxAnswerTokens+PromptTemplateReserve > ContextTokenLimit || result.Truncated == 0 || counter.counts > MaxEvidenceItems+5 {
		t.Fatalf("native counting exceeded the budget or lost coverage disclosure: tokens=%d truncated=%d counts=%d err=%v", result.InputTokens, result.Truncated, counter.counts, err)
	}
}

type interruptedAdaptiveCounter struct {
	adaptiveTokenCounter
	cancel context.CancelFunc
}

func (c *interruptedAdaptiveCounter) CountInputTokens(ctx context.Context, system, user string) (int, error) {
	if c.counts > 0 {
		c.cancel()
		return 0, ctx.Err()
	}
	return c.adaptiveTokenCounter.CountInputTokens(ctx, system, user)
}

func TestAdaptiveMemoryCancellationNeverGenerates(t *testing.T) {
	id := strings.Repeat("c", 64)
	retriever := &testRetriever{evidence: []Evidence{{SourceID: id, Text: strings.Repeat("saved detail ", 1000)}}}
	generator := &testGenerator{answer: ModelAnswer{Text: "A saved detail.", SourceIDs: []string{id}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	counter := &interruptedAdaptiveCounter{adaptiveTokenCounter: adaptiveTokenCounter{bytesPerToken: 4}, cancel: cancel}
	_, err := NewService(retriever, generator, counter, ContextTokenLimit).Ask(ctx, "Summarize my saved planning notes.")
	if !errors.Is(err, context.Canceled) || generator.calls != 0 {
		t.Fatalf("cancelled expansion generated an answer: calls=%d err=%v", generator.calls, err)
	}
}

func TestAdaptivePackingPropagatesCancellationWhenPackingFails(t *testing.T) {
	for _, general := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		counter := &adaptiveSmallContextCounter{adaptiveTokenCounter{bytesPerToken: 4}}
		var err error
		if general {
			_, _, err = prepareGeneralInput(ctx, counter, 2560, 0, func(int) (generalContext, error) {
				cancel()
				return generalContext{}, ErrContext
			})
		} else {
			_, _, err = prepareMemoryInput(ctx, counter, 2560, MaxEvidenceItems, func(int, int) (memoryContext, error) {
				cancel()
				return memoryContext{}, ErrContext
			})
		}
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("general=%t masked cancellation: %v", general, err)
		}
	}
}

type failingAdaptiveCounter struct{ adaptiveTokenCounter }

func (c *failingAdaptiveCounter) CountInputTokens(ctx context.Context, system, user string) (int, error) {
	if c.counts > 0 {
		return 0, errors.New("synthetic tokenizer outage")
	}
	return c.adaptiveTokenCounter.CountInputTokens(ctx, system, user)
}

func TestAdaptiveMemoryRetainsAdmittedBaselineWhenExpansionCountFails(t *testing.T) {
	id := strings.Repeat("d", 64)
	retriever := &testRetriever{evidence: []Evidence{{SourceID: id, Text: strings.Repeat("saved detail ", 1000)}}}
	generator := &testGenerator{answer: ModelAnswer{Text: "A saved detail.", SourceIDs: []string{id}}}
	counter := &failingAdaptiveCounter{adaptiveTokenCounter{bytesPerToken: 4}}
	result, err := NewService(retriever, generator, counter, ContextTokenLimit).Ask(context.Background(), "Summarize my saved planning notes.")
	if err != nil || generator.calls != 1 || result.Truncated == 0 || result.InputTokens+MaxAnswerTokens+PromptTemplateReserve > ContextTokenLimit {
		t.Fatalf("optional tokenizer failure lost the admitted baseline: calls=%d truncated=%d tokens=%d err=%v", generator.calls, result.Truncated, result.InputTokens, err)
	}
}

type adaptiveCompletionStub struct{ appleCompletionStub }

func (*adaptiveCompletionStub) AdaptiveInputByteLimit() int { return model.MaxRequestBytes }

func TestAdaptiveGeneratorEnforcesWireLimitSeparatelyFromTokens(t *testing.T) {
	client := &adaptiveCompletionStub{appleCompletionStub: appleCompletionStub{text: `{"answer":"Saved fact.","source_labels":["S1"],"insufficient_evidence":false}`}}
	generator := &OllamaGenerator{client: client, schema: []byte(appleAnswerSchema)}
	packed := PackedContext{System: "Use evidence.", User: strings.Repeat("Saved fact. ", 900), SourceIDs: []string{strings.Repeat("e", 64)}}
	packed.InputBytes = len(packed.System) + len(packed.User)
	if packed.InputBytes <= ContextTokenLimit || packed.InputBytes > model.MaxRequestBytes {
		t.Fatal("invalid expanded fixture", packed.InputBytes)
	}
	if _, err := generator.Generate(context.Background(), packed, MaxAnswerTokens); err != nil || len(client.requests) != 1 {
		t.Fatalf("valid expanded request was rejected: calls=%d err=%v", len(client.requests), err)
	}
	packed.User = strings.Repeat("x", model.MaxRequestBytes)
	packed.InputBytes = len(packed.System) + len(packed.User)
	if _, err := generator.Generate(context.Background(), packed, MaxAnswerTokens); !errors.Is(err, ErrContext) || len(client.requests) != 1 {
		t.Fatalf("overlong wire request reached the provider: calls=%d err=%v", len(client.requests), err)
	}
}
