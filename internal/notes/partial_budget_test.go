package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/model"
)

type partialBudgetExtractor struct{ calls int }

func (e *partialBudgetExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	text := strings.TrimSpace(source.Text())
	if strings.Contains(text, "\n") {
		return nil, ErrModelBudget
	}
	e.calls++
	return []Proposal{{Kind: Task, Text: text}}, nil
}

type controlledSecondChunkExtractor struct{ control error }

func (e controlledSecondChunkExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]Proposal, error) {
	text := strings.TrimSpace(source.Text())
	if strings.Contains(text, "\n") {
		return nil, ErrModelBudget
	}
	if text == "Second action" {
		return nil, errors.Join(ErrModelBudget, e.control)
	}
	return []Proposal{{Kind: Task, Text: text}}, nil
}

func TestPartialModelWorkDoesNotMaskCancellationOrPreemption(t *testing.T) {
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "First action\nSecond action", MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, control := range []error{context.Canceled, context.DeadlineExceeded, model.ErrBackgroundPreempted} {
		t.Run(control.Error(), func(t *testing.T) {
			remaining := 2
			proposals, _, err := extractNoteSuggestions(context.Background(), controlledSecondChunkExtractor{control}, source, &remaining)
			if !errors.Is(err, control) || len(proposals) != 0 {
				t.Fatalf("interrupted extraction exposed partial work: proposals=%+v err=%v", proposals, err)
			}
		})
	}
}

func TestSavedNoteKeepsPartialModelSuggestionsAtCallLimit(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: maxNoteExtractCalls + 1}
	extractor := &partialBudgetExtractor{}
	var source strings.Builder
	for i := 0; i <= maxNoteExtractCalls; i++ {
		fmt.Fprintf(&source, "Action item %03d\n", i)
	}
	result, err := NewService(repo, extractor, nil).Add(context.Background(), source.String())
	if err != nil || result.Processing != ProcessingModelIncomplete || len(repo.items) != maxNoteExtractCalls || repo.note.Text() != source.String() {
		t.Fatalf("partial model work not saved honestly: result=%+v saved=%d calls=%d err=%v", result, len(repo.items), extractor.calls, err)
	}
	for _, proposal := range repo.items {
		if proposal.SourceID != result.SourceID || proposal.Confirmed {
			t.Fatalf("partial suggestion lost its source or was confirmed: %+v", proposal)
		}
	}
}

func TestModelBudgetKeepsValidatedEarlierChunkAndReportsIncomplete(t *testing.T) {
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "First action\nSecond action", MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	extractor := &partialBudgetExtractor{}
	remaining := 1
	proposals, incomplete, err := extractNoteSuggestions(context.Background(), extractor, source, &remaining)
	if err != nil || !incomplete || remaining != 0 || extractor.calls != 1 || len(proposals) != 1 || proposals[0].Text != "First action" {
		t.Fatalf("successful earlier work was lost or coverage overstated: proposals=%+v incomplete=%v remaining=%d calls=%d err=%v", proposals, incomplete, remaining, extractor.calls, err)
	}
}
