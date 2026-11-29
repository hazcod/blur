package notes

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
)

type boundedProposalRepository struct {
	note     capture.SanitizedObservation
	items    map[string]Proposal
	capacity int
}

func (r *boundedProposalRepository) SaveNote(_ context.Context, source capture.SanitizedObservation, _ time.Time) error {
	r.note = source
	return nil
}
func (r *boundedProposalRepository) SaveProposals(ctx context.Context, _ string, proposals []Proposal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	newIDs := map[string]bool{}
	for _, proposal := range proposals {
		if _, ok := r.items[proposal.ID]; !ok {
			newIDs[proposal.ID] = true
		}
	}
	if len(r.items)+len(newIDs) > r.capacity {
		return ErrSuggestionCapacity
	}
	for _, proposal := range proposals {
		r.items[proposal.ID] = proposal
	}
	return nil
}

func TestExplicitSuggestionPagesPrecedeModelWhenCapacityFills(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 9}
	var text strings.Builder
	for i := 0; i < 9; i++ {
		fmt.Fprintf(&text, "TODO: Complete item %d\n", i)
	}
	text.WriteString("After the meeting, send the revised plan.")
	service := NewService(repo, testExtractor{proposals: []Proposal{{Kind: Task, Text: "Send the revised plan"}}}, nil)
	result, err := service.Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingSuggestionCapacity || !result.ProposalsPaged || len(repo.items) != 9 {
		t.Fatalf("capacity did not retain all explicit items: count=%d result=%+v err=%v", len(repo.items), result, err)
	}
	for _, proposal := range repo.items {
		if !strings.HasPrefix(proposal.Text, "Complete item ") || proposal.Confirmed || proposal.SourceID != result.SourceID {
			t.Fatalf("model suggestion displaced an explicit task: %+v", proposal)
		}
	}
}

func TestExplicitSuggestionPagesSurviveModelBudgetFailure(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 20}
	var text strings.Builder
	for i := 0; i < 9; i++ {
		fmt.Fprintf(&text, "TODO: Complete item %d\n", i)
	}
	service := NewService(repo, failingExtractor{err: ErrModelBudget}, nil)
	result, err := service.Add(context.Background(), text.String())
	if err != nil || result.Processing != ProcessingBudget || !result.ProposalsPaged || len(repo.items) != 9 {
		t.Fatalf("model failure hid explicit tasks: count=%d result=%+v err=%v", len(repo.items), result, err)
	}
}

func TestExplicitSuggestionPagesDeduplicateAcrossPageBoundaries(t *testing.T) {
	repo := &boundedProposalRepository{items: map[string]Proposal{}, capacity: 20}
	var text strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&text, "TODO: Complete item %d\nTODO: Complete item %d\n", i, i)
	}
	result, err := NewService(repo, nil, nil).Add(context.Background(), text.String())
	if err != nil || !result.ProposalsPaged || len(repo.items) != 12 {
		t.Fatalf("duplicates displaced later items: count=%d result=%+v err=%v", len(repo.items), result, err)
	}
}
