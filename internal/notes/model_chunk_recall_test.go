package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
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
	if err != nil || result.Processing != ProcessingModel || len(repo.items) != 16 || len(extractor.chunks) != 2 {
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
	if err != nil || result.Processing != ProcessingSuggestionCapacity || len(repo.items) != 8 || repo.note.Text() != text.String() || len(extractor.chunks) != 2 {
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
