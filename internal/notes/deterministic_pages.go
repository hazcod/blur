package notes

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hazcod/blur/internal/capture"
)

func suggestionSaveState(err error) ProcessingState {
	if errors.Is(err, ErrSuggestionCapacity) {
		return ProcessingSuggestionCapacity
	}
	return ProcessingSuggestionsUnavailable
}

// Explicit markers take precedence over model-derived suggestions when the
// current projection fills. Both remain unconfirmed and source-linked.
func (s *Service) savePreparedSuggestions(ctx context.Context, source capture.SanitizedObservation, at time.Time, result *Result) error {
	count := result.deterministicCount
	if count < 0 || count > len(result.Proposals) {
		return ErrInvalid
	}
	if err := s.saveProposalBatches(ctx, source.ContentID(), result.Proposals[:count]); err != nil {
		return err
	}
	// With fewer than a page of explicit markers, deterministic() already
	// scanned the complete note; avoid a second pass over large plain notes.
	if count == MaxProposals {
		paged, err := s.saveDeterministicOverflow(ctx, source, at)
		result.ProposalsPaged = paged
		if err != nil {
			return err
		}
	}
	return s.saveProposalBatches(ctx, source.ContentID(), result.Proposals[count:])
}

// Each write is bounded. If the projection cannot admit an entire page,
// retain candidates that still fit and report the first unadmitted item.
func (s *Service) saveProposalBatches(ctx context.Context, sourceID string, proposals []Proposal) error {
	for start := 0; start < len(proposals); start += MaxProposals {
		end := min(start+MaxProposals, len(proposals))
		page := proposals[start:end]
		err := s.repository.SaveProposals(ctx, sourceID, page)
		if errors.Is(err, ErrSuggestionCapacity) && len(page) > 1 {
			for i := range page {
				if err := s.repository.SaveProposals(ctx, sourceID, page[i:i+1]); err != nil {
					return err
				}
			}
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// saveDeterministicOverflow continues through the original source in bounded
// proposal batches. The ordinary receipt already saved the first page. The
// saved source itself remains the authority if a later page cannot be admitted.
func (s *Service) saveDeterministicOverflow(ctx context.Context, source capture.SanitizedObservation, at time.Time) (bool, error) {
	text := source.Text()
	seen := 0
	paged := false
	page := make([]Proposal, 0, MaxProposals)
	flush := func() error {
		if len(page) == 0 {
			return nil
		}
		err := s.saveProposalBatches(ctx, source.ContentID(), page)
		page = page[:0]
		return err
	}
	for offset := 0; offset < len(text); {
		if err := ctx.Err(); err != nil {
			return paged, err
		}
		end := strings.IndexByte(text[offset:], '\n')
		next := len(text)
		if end >= 0 {
			end += offset
			next = end + 1
		} else {
			end = len(text)
		}
		p, present, valid := deterministicLine(text[offset:end], source.ContentID(), at)
		if !valid {
			return paged, ErrInvalid
		}
		if present {
			seen++
			if seen > MaxProposals {
				paged = true
				page = appendUnique(page, p)
				if len(page) == MaxProposals {
					if err := flush(); err != nil {
						return paged, err
					}
				}
			}
		}
		offset = next
	}
	return paged, flush()
}
