package notes

import (
	"context"
	"errors"
	"time"

	"github.com/hazcod/blur/internal/capture"
)

var ErrSourceUnavailable = errors.New("notes: saved source unavailable")
var ErrSourceTimeUnknown = errors.New("notes: saved source time unknown")

// SavedNoteReader reads the exact immutable sanitized evidence and its original
// durable timestamp. A processor never recreates evidence with SaveNote.
type SavedNoteReader interface {
	GetObservationWithCaptureTime(context.Context, string) (capture.SanitizedObservation, time.Time, bool, error)
}

// CommitGuard makes a brief publication atomic with the caller's current
// consent and memory epoch. It must invoke write at most once, synchronously.
// Guard locks are acquired before this service's model-generation read lock.
type CommitGuard func(write func() error) error

// ProcessSavedNote extracts optional suggestions from an already saved note.
// It never saves/resends another source or activates a task. Repository proposal
// writes must revalidate source membership in their write transaction, as the
// durable store does. Desktop callers additionally supply their deletion and
// provider-consent publication fence.
func (s *Service) ProcessSavedNote(ctx context.Context, sourceID string, guards ...CommitGuard) (Result, error) {
	return s.processSavedNote(ctx, sourceID, time.Time{}, time.Time{}, time.Time{}, guards...)
}

// ProcessSavedNoteAt interprets an authenticated later save of identical text
// on its own day. Ordinary source reprocessing uses ProcessSavedNote.
func (s *Service) ProcessSavedNoteAt(ctx context.Context, sourceID string, at, start, end time.Time, guards ...CommitGuard) (Result, error) {
	if at.IsZero() || start.IsZero() || !end.After(start) || at.Before(start) || !at.Before(end) {
		return Result{}, ErrInvalid
	}
	return s.processSavedNote(ctx, sourceID, at, start, end, guards...)
}

func (s *Service) processSavedNote(ctx context.Context, sourceID string, savedOccurrence, start, end time.Time, guards ...CommitGuard) (Result, error) {
	if s == nil || s.repository == nil || ctx == nil || len(sourceID) != 64 || len(guards) > 1 || len(guards) == 1 && guards[0] == nil {
		return Result{}, ErrInvalid
	}
	for _, c := range sourceID {
		if c < '0' || c > '9' {
			if c < 'a' || c > 'f' {
				return Result{}, ErrInvalid
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	reader, ok := s.repository.(SavedNoteReader)
	if !ok {
		return Result{}, ErrSourceUnavailable
	}
	source, firstAt, found, err := reader.GetObservationWithCaptureTime(ctx, sourceID)
	if err != nil {
		return Result{}, err
	}
	if !found || source.Validate() != nil || source.ContentID() != sourceID || source.AppID() != "sh.blur.notes" || !validNoteDomain(source.Domain()) || firstAt.IsZero() {
		return Result{}, ErrSourceUnavailable
	}
	if current, ok := s.repository.(interface {
		IsCurrentNoteSource(context.Context, string) (bool, error)
	}); ok {
		live, err := current.IsCurrentNoteSource(ctx, sourceID)
		if err != nil {
			return Result{}, err
		}
		if !live {
			return Result{}, ErrSourceUnavailable
		}
	}
	at := firstAt
	var writer proposalWriter
	if savedOccurrence.IsZero() {
		writer, err = s.savedNoteProposalWriter(ctx, sourceID)
	} else {
		at = savedOccurrence
		if at.Equal(firstAt) {
			if scoped, ok := s.repository.(WindowedProposalRepository); ok {
				writer = func(ctx context.Context, id string, proposals []Proposal) error {
					return scoped.SaveProposalsInWindow(ctx, id, proposals, start, end)
				}
			} else {
				err = ErrWindowedSuggestionsUnavailable
			}
		} else if scoped, ok := s.repository.(NoteSaveDayRepository); ok {
			writer = func(ctx context.Context, id string, proposals []Proposal) error {
				return scoped.SaveProposalsForSighting(ctx, id, proposals, at, start, end)
			}
		} else {
			err = ErrWindowedSuggestionsUnavailable
		}
	}
	if err != nil {
		return Result{SourceID: sourceID, CreatedAt: at, Processing: ProcessingSuggestionsUnavailable}, err
	}
	result, generation, deferred := s.prepare(ctx, source, at, true)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if deferred != nil {
		return result, deferred
	}
	if result.Processing != ProcessingModel && result.Processing != ProcessingModelIncomplete {
		if generation.Err() != nil {
			// The model was replaced while it worked and its request ended
			// in time. That withdraws the work, exactly as the guarded
			// write below does when the provider answers anyway; it is not
			// a model that failed.
			result.Processing = suggestionSaveState(context.Canceled)
			return result, context.Canceled
		}
		if result.Processing == ProcessingDeterministic {
			result.Processing = ProcessingUnavailable
		}
		return result, nil
	}
	write := func() error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.modelCtx != generation || generation.Err() != nil {
			return context.Canceled
		}
		current, savedAt, found, err := reader.GetObservationWithCaptureTime(ctx, sourceID)
		if err != nil {
			return err
		}
		if !found || current.ContentID() != sourceID || !savedAt.Equal(firstAt) {
			return ErrSourceUnavailable
		}
		return s.savePreparedSuggestionsWithWriter(ctx, source, at, &result, writer)
	}
	if len(guards) == 1 {
		err = guards[0](write)
	} else {
		err = write()
	}
	if err != nil {
		result.Processing = suggestionSaveState(err)
		if errors.Is(err, ErrSuggestionCapacity) {
			return result, nil
		}
	}
	return result, err
}
