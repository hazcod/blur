package notes

import (
	"context"
	"errors"
	"time"
)

// WindowedProposalRepository binds a replay to an existing local-day
// projection, even if the machine's time zone has changed since capture.
type WindowedProposalRepository interface {
	SaveProposalsInWindow(context.Context, string, []Proposal, time.Time, time.Time) error
}

type savedNoteWindowReader interface {
	SavedNoteWindow(context.Context, string) (time.Time, time.Time, error)
}

// NoteSaveDayRepository resolves a particular committed save, including a
// later save of an identical source, before model work can outlive its zone.
type NoteSaveDayRepository interface {
	NoteSaveWindow(context.Context, string, time.Time) (time.Time, time.Time, bool, error)
	SaveProposalsForSighting(context.Context, string, []Proposal, time.Time, time.Time, time.Time) error
}

func (s *Service) noteSaveProposalWriter(ctx context.Context, sourceID string, at time.Time) (proposalWriter, time.Time, time.Time, error) {
	repository, ok := s.repository.(NoteSaveDayRepository)
	if !ok {
		return s.repository.SaveProposals, time.Time{}, time.Time{}, nil
	}
	start, end, original, err := repository.NoteSaveWindow(ctx, sourceID, at)
	if err != nil {
		return nil, time.Time{}, time.Time{}, err
	}
	if original {
		scoped, ok := s.repository.(WindowedProposalRepository)
		if !ok {
			return nil, time.Time{}, time.Time{}, ErrWindowedSuggestionsUnavailable
		}
		return func(ctx context.Context, id string, proposals []Proposal) error {
			return scoped.SaveProposalsInWindow(ctx, id, proposals, start, end)
		}, start, end, nil
	}
	return func(ctx context.Context, id string, proposals []Proposal) error {
		return repository.SaveProposalsForSighting(ctx, id, proposals, at, start, end)
	}, start, end, nil
}

var ErrWindowedSuggestionsUnavailable = errors.New("notes: day-scoped suggestion storage unavailable")

func (s *Service) savedNoteProposalWriter(ctx context.Context, sourceID string) (proposalWriter, error) {
	reader, ok := s.repository.(savedNoteWindowReader)
	if !ok {
		return s.repository.SaveProposals, nil
	}
	writer, ok := s.repository.(WindowedProposalRepository)
	if !ok {
		return nil, ErrWindowedSuggestionsUnavailable
	}
	start, end, err := reader.SavedNoteWindow(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, sourceID string, proposals []Proposal) error {
		return writer.SaveProposalsInWindow(ctx, sourceID, proposals, start, end)
	}, nil
}

// ProcessSavedNoteReceipt creates only explicit local suggestions after an edit.
// Optional model extraction remains on the client's background queue.
func (s *Service) ProcessSavedNoteReceipt(ctx context.Context, sourceID string, guards ...CommitGuard) (Result, error) {
	return s.processSavedNoteReceipt(ctx, sourceID, time.Time{}, time.Time{}, guards...)
}

// ProcessSavedNoteReceiptOnDay uses the source's own recorded local-day
// boundaries. Multiple sources on the same calendar date can have different
// zones after travel.
func (s *Service) ProcessSavedNoteReceiptOnDay(ctx context.Context, sourceID, date string, guards ...CommitGuard) (Result, error) {
	if s == nil || s.repository == nil || ctx == nil {
		return Result{}, ErrInvalid
	}
	reader, ok := s.repository.(savedNoteWindowReader)
	if !ok {
		return Result{}, ErrWindowedSuggestionsUnavailable
	}
	start, end, err := reader.SavedNoteWindow(ctx, sourceID)
	if err != nil {
		return Result{}, err
	}
	if start.Format("2006-01-02") != date {
		return Result{}, ErrSourceUnavailable
	}
	return s.processSavedNoteReceipt(ctx, sourceID, start, end, guards...)
}

// ProcessSavedNoteReceiptInWindow avoids publishing suggestions to another day
// when a dated view references an older source. The end is exclusive.
func (s *Service) ProcessSavedNoteReceiptInWindow(ctx context.Context, sourceID string, start, end time.Time, guards ...CommitGuard) (Result, error) {
	if start.IsZero() || !end.After(start) {
		return Result{}, ErrInvalid
	}
	return s.processSavedNoteReceipt(ctx, sourceID, start, end, guards...)
}

func (s *Service) processSavedNoteReceipt(ctx context.Context, sourceID string, start, end time.Time, guards ...CommitGuard) (Result, error) {
	if s == nil || ctx == nil || len(guards) > 1 || len(guards) == 1 && guards[0] == nil {
		return Result{}, ErrInvalid
	}
	r, ok := s.repository.(SavedNoteReader)
	if !ok {
		return Result{}, ErrSourceUnavailable
	}
	o, at, found, err := r.GetObservationWithCaptureTime(ctx, sourceID)
	if err != nil {
		return Result{}, err
	}
	if !found || o.Validate() != nil || o.AppID() != "sh.blur.notes" || !validNoteDomain(o.Domain()) || o.ContentID() != sourceID {
		return Result{}, ErrSourceUnavailable
	}
	if !start.IsZero() {
		if classifier, ok := s.repository.(interface{ IsObservationTimeKnown(time.Time) bool }); at.IsZero() || ok && !classifier.IsObservationTimeKnown(at) {
			return Result{}, ErrSourceTimeUnknown
		}
		if at.Before(start) || !at.Before(end) {
			return Result{}, ErrSourceUnavailable
		}
	}
	result, _, _ := s.prepare(ctx, o, at, false)
	if result.Processing != ProcessingDeterministic {
		return result, nil
	}
	var writer proposalWriter
	if !start.IsZero() {
		scoped, ok := s.repository.(WindowedProposalRepository)
		if !ok {
			result.Processing = ProcessingSuggestionsUnavailable
			return result, ErrWindowedSuggestionsUnavailable
		}
		writer = func(ctx context.Context, sourceID string, proposals []Proposal) error {
			return scoped.SaveProposalsInWindow(ctx, sourceID, proposals, start, end)
		}
	} else {
		var savedStart, savedEnd time.Time
		writer, savedStart, savedEnd, err = s.noteSaveProposalWriter(ctx, sourceID, at)
		if err != nil {
			result.Processing = ProcessingSuggestionsUnavailable
			return result, err
		}
		if !savedStart.IsZero() {
			result.SaveDay, result.SaveStart, result.SaveEnd = savedStart.Format("2006-01-02"), savedStart, savedEnd
		}
	}
	err = s.savePreparedSuggestionsWithWriter(ctx, o, at, &result, writer, guards...)
	if err != nil {
		result.Processing = suggestionSaveState(err)
		if result.Processing != ProcessingSuggestionCapacity {
			return result, err
		}
	}
	return result, nil
}
