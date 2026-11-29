package notes

import (
	"context"
	"time"
)

// ProcessSavedNoteReceipt creates only explicit local suggestions after an edit.
// Optional model extraction remains on the client's background queue.
func (s *Service) ProcessSavedNoteReceipt(ctx context.Context, sourceID string, guards ...CommitGuard) (Result, error) {
	return s.processSavedNoteReceipt(ctx, sourceID, time.Time{}, time.Time{}, guards...)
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
	err = s.savePreparedSuggestions(ctx, o, at, &result, guards...)
	if err != nil {
		result.Processing = suggestionSaveState(err)
		if result.Processing != ProcessingSuggestionCapacity {
			return result, err
		}
	}
	return result, nil
}
