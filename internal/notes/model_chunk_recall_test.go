package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/model"
)

type splitModelTaskExtractor struct{ chunks []string }

func (e *splitModelTaskExtractor) Extract(_ context.Context, observation capture.SanitizedObservation) ([]Proposal, error) {
	lines := strings.Split(strings.TrimSpace(observation.Text()), "\n")
	if len(lines) > 8 {
		return nil, ErrModelBudget
	}
	e.chunks = append(e.chunks, observation.Text())
	var proposals []Proposal
	for _, line := range lines {
		if line != "" {
			proposals = append(proposals, Proposal{Kind: Task, Text: line})
		}
	}
	return proposals, nil
}

func TestModelNoteChunksContinueAfterFirstFullProposalPage(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &splitModelTaskExtractor{}
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 16 || len(extractor.chunks) < 2 {
		t.Fatalf("later model chunk was skipped: saved=%d chunks=%d result=%+v err=%v", len(repo.items), len(extractor.chunks), result, err)
	}
	for _, proposal := range repo.items {
		if proposal.SourceID != result.SourceID || proposal.Confirmed {
			t.Fatalf("model suggestion lost source attribution: %+v", proposal)
		}
	}
}

type invalidLaterChunkExtractor struct{}

func (invalidLaterChunkExtractor) Extract(_ context.Context, observation capture.SanitizedObservation) ([]Proposal, error) {
	lines := strings.Split(strings.TrimSpace(observation.Text()), "\n")
	if len(lines) > 8 {
		return nil, ErrModelBudget
	}
	if strings.Contains(observation.Text(), "item 15") {
		return []Proposal{{Kind: "unsupported", Text: "Invalid candidate"}}, nil
	}
	return []Proposal{{Kind: Task, Text: "A valid earlier candidate"}}, nil
}

func TestInvalidLaterModelChunkDoesNotPublishEarlierModelOutput(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	result, err := NewService(repo, invalidLaterChunkExtractor{}, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingInvalidOutput || len(repo.items) != 0 || repo.note.Text() != text.String() {
		t.Fatalf("invalid later chunk published partial model output or lost the source: result=%+v saved=%d err=%v", result, len(repo.items), err)
	}
}

type chunkQuestionsExtractor struct{}

func (chunkQuestionsExtractor) Extract(_ context.Context, observation capture.SanitizedObservation) ([]Proposal, error) {
	lines := strings.Split(strings.TrimSpace(observation.Text()), "\n")
	if len(lines) > 8 {
		return nil, ErrModelBudget
	}
	return []Proposal{{Kind: Question, Text: "Who owns " + strings.TrimSpace(lines[0]) + "?"}}, nil
}

func TestSplitMeetingStillLimitsClarificationToOneQuestion(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Meeting item %02d\n", i)
	}
	result, err := NewService(repo, chunkQuestionsExtractor{}, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 1 {
		t.Fatalf("split meeting produced duplicate clarification questions: result=%+v saved=%d err=%v", result, len(repo.items), err)
	}
}

func TestInvalidModelOutputDoesNotDiscardExplicitTodo(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	bad := testExtractor{proposals: []Proposal{{Kind: "unsupported", Text: "Invalid candidate"}}}
	result, err := NewService(repo, bad, nil).Add(context.Background(), "TODO: Keep the explicit task\nAfter our meeting, discuss the plan.")
	if err != nil || result.Processing != ProcessingInvalidOutput || len(repo.items) != 1 {
		t.Fatalf("invalid model output discarded explicit local work: result=%+v saved=%d err=%v", result, len(repo.items), err)
	}
}

func TestModelCannotBypassPerCallProposalLimit(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	var proposals []Proposal
	for i := 0; i < MaxProposals+1; i++ {
		proposals = append(proposals, Proposal{Kind: Task, Text: fmt.Sprintf("Task %d", i)})
	}
	result, err := NewService(repo, testExtractor{proposals: proposals}, nil).Add(context.Background(), "A short saved note.")
	if err != nil || result.Processing != ProcessingInvalidOutput || len(repo.items) != 0 {
		t.Fatalf("oversized model output was accepted: result=%+v saved=%d err=%v", result, len(repo.items), err)
	}
}

func TestSplitModelSuggestionsReportProjectionCapacity(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 8}
	extractor := &splitModelTaskExtractor{}
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingSuggestionCapacity || len(repo.items) != 8 || repo.note.Text() != text.String() || len(extractor.chunks) < 2 {
		t.Fatalf("projection capacity hid unfinished suggestions: result=%+v saved=%d chunks=%d err=%v", result, len(repo.items), len(extractor.chunks), err)
	}
}

type blockingSecondChunkExtractor struct {
	started chan struct{}
	release chan struct{}
}

func (e *blockingSecondChunkExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	lines := strings.Split(strings.TrimSpace(source.Text()), "\n")
	if len(lines) > 8 {
		return nil, ErrModelBudget
	}
	if strings.Contains(source.Text(), "item 15") {
		close(e.started)
		<-e.release // Deliberately ignores cancellation.
	}
	return []Proposal{{Kind: Task, Text: strings.TrimSpace(lines[0])}}, nil
}

func TestDeletedSourceCannotPublishAfterBlockedLaterModelChunk(t *testing.T) {
	repo := &savedRepository{}
	extractor := &blockingSecondChunkExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := NewService(repo, extractor, nil)
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	receipt, err := service.AddReceipt(context.Background(), text.String())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := service.ProcessSavedNote(context.Background(), receipt.SourceID); done <- err }()
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("later model chunk did not start")
	}
	repo.mu.Lock()
	repo.present = false
	repo.mu.Unlock()
	close(extractor.release)
	if err := <-done; !errors.Is(err, ErrSourceUnavailable) || repo.proposalWrites != 0 {
		t.Fatalf("late chunk restored deleted source suggestions: err=%v writes=%d", err, repo.proposalWrites)
	}
}

type saturatedModelExtractor struct{ calls int }

func (e *saturatedModelExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	e.calls++
	lines := strings.Split(strings.TrimSpace(source.Text()), "\n")
	var proposals []Proposal
	for _, line := range lines {
		if line != "" && len(proposals) < MaxProposals {
			proposals = append(proposals, Proposal{Kind: Task, Text: line})
		}
	}
	return proposals, nil
}

func TestSaturatedFittingModelRequestContinuesIntoLaterLines(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &saturatedModelExtractor{}
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 16 || extractor.calls < 3 {
		t.Fatalf("full fitting model output hid later lines: saved=%d calls=%d result=%+v err=%v", len(repo.items), extractor.calls, result, err)
	}
}

type alwaysSaturatedExtractor struct{}

func (alwaysSaturatedExtractor) Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error) {
	var proposals []Proposal
	for i := 0; i < MaxProposals; i++ {
		proposals = append(proposals, Proposal{Kind: Task, Text: fmt.Sprintf("Synthetic action %d", i)})
	}
	return proposals, nil
}

func TestUnsplittableSaturatedModelOutputReportsIncomplete(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	result, err := NewService(repo, alwaysSaturatedExtractor{}, nil).Add(context.Background(), "One unbroken synthetic source sentence.")
	if err != nil || result.Processing != ProcessingState("model_incomplete") || len(repo.items) != 8 {
		t.Fatalf("ambiguous saturated response was treated as complete: saved=%d result=%+v err=%v", len(repo.items), result, err)
	}
}

func TestSaturatedExpansionHonorsModelCallBudgetAndReportsIncomplete(t *testing.T) {
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n", MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	remaining := 3
	proposals, incomplete, err := extractNoteSuggestions(context.Background(), alwaysSaturatedExtractor{}, source, &remaining)
	if err != nil || !incomplete || remaining != 0 || len(proposals) != 8 {
		t.Fatalf("bounded expansion hid unfinished work: suggestions=%d remaining=%d incomplete=%t err=%v", len(proposals), remaining, incomplete, err)
	}
}

func TestExactlyEightDistinctActionsAreNotDuplicatedDuringExpansion(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &saturatedModelExtractor{}
	var text strings.Builder
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 8 || extractor.calls != 3 {
		t.Fatalf("expansion duplicated a complete eight-item result: saved=%d calls=%d result=%+v err=%v", len(repo.items), extractor.calls, result, err)
	}
}

type joinedBudgetControlExtractor struct {
	err   error
	calls int
}

func (e *joinedBudgetControlExtractor) Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error) {
	e.calls++
	return nil, e.err
}

func TestNoteBudgetRetryDoesNotSwallowCancellationOrPreemption(t *testing.T) {
	for _, control := range []error{context.Canceled, context.DeadlineExceeded, model.ErrBackgroundPreempted} {
		t.Run(control.Error(), func(t *testing.T) {
			source, _ := capture.SanitizeObservation("sh.blur.notes", "local", "first line\nsecond line\n", MaxNoteBytes)
			extractor := &joinedBudgetControlExtractor{err: errors.Join(ErrModelBudget, control)}
			remaining := 8
			_, _, err := extractNoteSuggestions(context.Background(), extractor, source, &remaining)
			if !errors.Is(err, control) || extractor.calls != 1 {
				t.Fatalf("control signal was treated as a split request: calls=%d err=%v", extractor.calls, err)
			}
		})
	}
}

type preemptedSaturatedExtractor struct{ calls int }

func (e *preemptedSaturatedExtractor) Extract(ctx context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	e.calls++
	if e.calls == 1 {
		return alwaysSaturatedExtractor{}.Extract(ctx, source)
	}
	return nil, errors.Join(ErrModelBudget, model.ErrBackgroundPreempted)
}

func TestSaturatedExpansionPropagatesJoinedPreemption(t *testing.T) {
	source, _ := capture.SanitizeObservation("sh.blur.notes", "local", "first line\nsecond line\n", MaxNoteBytes)
	extractor := &preemptedSaturatedExtractor{}
	remaining := 8
	_, _, err := extractNoteSuggestions(context.Background(), extractor, source, &remaining)
	if !errors.Is(err, model.ErrBackgroundPreempted) || extractor.calls != 2 {
		t.Fatalf("optional expansion swallowed preemption: calls=%d err=%v", extractor.calls, err)
	}
}

type firstOnlyCommitmentExtractor struct{ calls int }

func (e *firstOnlyCommitmentExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	e.calls++
	for _, line := range strings.Split(source.Text(), "\n") {
		if strings.HasPrefix(line, "I will ") {
			return []Proposal{{Kind: Task, Text: strings.TrimSpace(line)}}, nil
		}
	}
	return nil, nil
}

func TestUnderfilledModelResponseStillChecksMultipleCommitmentLines(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &firstOnlyCommitmentExtractor{}
	var text strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&text, "I will send synthetic report %02d to Mira.\n", i)
	}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 12 || extractor.calls < 12 {
		t.Fatalf("underfilled model output hid later commitments: saved=%d calls=%d result=%+v err=%v", len(repo.items), extractor.calls, result, err)
	}
}

func TestOptionalExpansionLeavesTimeToSavePartialSuggestions(t *testing.T) {
	source, _ := capture.SanitizeObservation("sh.blur.notes", "local", "first line\nsecond line\n", MaxNoteBytes)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	remaining := 8
	proposals, incomplete, err := extractNoteSuggestions(ctx, alwaysSaturatedExtractor{}, source, &remaining)
	if err != nil || !incomplete || remaining != 7 || len(proposals) != 8 {
		t.Fatalf("expansion consumed the save-time reserve: count=%d remaining=%d incomplete=%t err=%v", len(proposals), remaining, incomplete, err)
	}
}

type emptyCommitmentExtractor struct{}

func (emptyCommitmentExtractor) Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error) {
	return nil, nil
}

func TestUnrecognizedSingleCommitmentReportsIncomplete(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	result, err := NewService(repo, emptyCommitmentExtractor{}, nil).Add(context.Background(), "I will send the Aurora report to Mira.")
	if err != nil || result.Processing != ProcessingModelIncomplete || len(repo.items) != 0 {
		t.Fatalf("unrecognized commitment was reported as complete: %+v %v", result, err)
	}
}

type countingEmptyNoteExtractor struct{ calls int }

func (e *countingEmptyNoteExtractor) Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error) {
	e.calls++
	return nil, nil
}

func TestOrdinaryMultilineNoteDoesNotTriggerUnnecessaryExpansion(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &countingEmptyNoteExtractor{}
	text := "Background and context.\nThe rollout is complete.\n> I will send an old quoted message.\nNo new commitments are recorded.\n"
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text)
	if err != nil || result.Processing != ProcessingModel || extractor.calls != 1 || len(repo.items) != 0 {
		t.Fatalf("ordinary context caused unnecessary inference: calls=%d result=%+v err=%v", extractor.calls, result, err)
	}
}

func TestExplicitTodoDoesNotCauseFalseModelIncompleteness(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &countingEmptyNoteExtractor{}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), "TODO: I will send the Aurora report to Mira.\n")
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 1 || extractor.calls != 1 {
		t.Fatalf("already saved explicit TODO was treated as a missed model commitment: result=%+v saved=%d calls=%d err=%v", result, len(repo.items), extractor.calls, err)
	}
}

func TestNegatedCommitmentsDoNotTriggerUnnecessaryReview(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &countingEmptyNoteExtractor{}
	text := "I will not send the report.\nI will never schedule that meeting.\nIk zal niet bellen.\n"
	result, err := NewService(repo, extractor, nil).Add(context.Background(), text)
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 0 || extractor.calls != 1 {
		t.Fatalf("negated commitments caused misleading review: result=%+v saved=%d calls=%d err=%v", result, len(repo.items), extractor.calls, err)
	}
}

type blockedSaturatedExtractor struct {
	started chan struct{}
	release chan struct{}
}

func (e *blockedSaturatedExtractor) Extract(ctx context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	close(e.started)
	<-e.release // Deliberately ignores cancellation.
	return alwaysSaturatedExtractor{}.Extract(ctx, source)
}

func TestRetiredModelCannotPublishSaturatedSuggestions(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 32}
	extractor := &blockedSaturatedExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := NewService(repo, extractor, nil)
	done := make(chan Result, 1)
	go func() {
		result, _ := service.Add(context.Background(), "TODO: Keep the explicit task")
		done <- result
	}()
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("model did not start")
	}
	service.SetExtractor(nil)
	close(extractor.release)
	result := <-done
	if result.Processing != ProcessingUnavailable || len(repo.items) != 1 {
		t.Fatalf("retired model published suggestions or erased explicit work: saved=%d result=%+v", len(repo.items), result)
	}
	for _, item := range repo.items {
		if item.Text != "Keep the explicit task" || item.SourceID != result.SourceID {
			t.Fatalf("unexpected suggestion survived model retirement: %+v", item)
		}
	}
}
