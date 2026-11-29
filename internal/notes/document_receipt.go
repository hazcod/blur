package notes

import "context"

// ProcessSavedNoteReceipt creates only explicit local suggestions after an edit.
// Optional model extraction remains on the client's background queue.
func (s *Service) ProcessSavedNoteReceipt(ctx context.Context, sourceID string) (Result, error) {
	if s == nil || ctx == nil {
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
	result, _, _ := s.prepare(ctx, o, at, false)
	if result.Processing != ProcessingDeterministic {
		return result, nil
	}
	err = s.savePreparedSuggestions(ctx, o, at, &result)
	if err != nil {
		result.Processing = suggestionSaveState(err)
		if result.Processing != ProcessingSuggestionCapacity {
			return result, err
		}
	}
	return result, nil
}
