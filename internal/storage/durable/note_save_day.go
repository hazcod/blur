package durable

import (
	"context"
	"time"

	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// NoteSaveWindow finds the day of this exact accepted occurrence. First saves
// use their recorded boundaries; repeat saves use the authenticated sighting
// and an unambiguous source-linked user change from that save.
func (s *Store) NoteSaveWindow(ctx context.Context, sourceID string, at time.Time) (time.Time, time.Time, bool, error) {
	if ctx == nil || !validHash(sourceID) || !validCaptureTime(at) || !validCaptureTime(at.Add(time.Nanosecond)) {
		return time.Time{}, time.Time{}, false, notes.ErrInvalid
	}
	source, first, found, err := s.GetObservationWithCaptureTime(ctx, sourceID)
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	if !found || source.AppID() != "sh.blur.notes" {
		return time.Time{}, time.Time{}, false, notes.ErrSourceUnavailable
	}
	if first.Equal(at) {
		start, end, err := s.SavedNoteWindow(ctx, sourceID)
		return start, end, true, err
	}
	visit, found, err := s.ObservationSightingAt(ctx, sourceID, at, at.Add(time.Nanosecond))
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	if !found || !visit.Equal(at) {
		return time.Time{}, time.Time{}, false, notes.ErrSourceUnavailable
	}
	var window noteSourceDay
	err = s.view(ctx, func(r bolt.Reader) error {
		current, err := s.isCurrentNoteSourceReader(r, sourceID)
		if err != nil {
			return err
		}
		if !current {
			return notes.ErrSourceUnavailable
		}
		window, err = s.legacyNoteSourceDayReader(r, sourceID, at)
		return err
	})
	return window.start, window.end, false, err
}
