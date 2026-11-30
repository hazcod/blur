package durable

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"github.com/hazcod/blur/internal/today"
)

// SavedNoteWindow returns the local day recorded when this exact revision was
// saved. Older records without that information are deliberately not guessed.
func (s *Store) SavedNoteWindow(ctx context.Context, sourceID string) (time.Time, time.Time, error) {
	if ctx == nil || !validHash(sourceID) {
		return time.Time{}, time.Time{}, notes.ErrInvalid
	}
	var window noteSourceDay
	err := s.view(ctx, func(r bolt.Reader) error {
		ref, mapped, err := s.noteDocumentSourceReader(r, sourceID)
		if err != nil {
			return err
		}
		current, err := s.isCurrentNoteSourceReader(r, sourceID)
		if err != nil {
			return err
		}
		if !current {
			return notes.ErrSourceUnavailable
		}
		source, found, err := s.getObservationReader(r, sourceID)
		if err != nil {
			return err
		}
		if !found || source.AppID() != "sh.blur.notes" {
			return notes.ErrSourceUnavailable
		}
		capturedAt, err := s.observationCapturedAtReader(r, sourceID)
		if err != nil {
			return err
		}
		if !s.IsObservationTimeKnown(capturedAt) {
			return notes.ErrSourceTimeUnknown
		}
		if !mapped || ref.Day == "" {
			window, err = s.legacyNoteSourceDayReader(r, sourceID, capturedAt)
			return err
		}
		encoded, found, err := s.readIndexValueReader(r, todayNamespace, ref.Day, today.MaxSnapshotBytes)
		defer clear(encoded)
		if err != nil {
			return err
		}
		if !found {
			return notes.ErrWindowedSuggestionsUnavailable
		}
		var snapshot today.Snapshot
		if json.Unmarshal(encoded, &snapshot) != nil || snapshot.Validate() != nil || snapshot.Date != ref.Day {
			return ErrCorrupt
		}
		if !hasSource(snapshot.SourceIDs, sourceID) {
			return notes.ErrWindowedSuggestionsUnavailable
		}
		if snapshot.Zone == "Local" {
			return notes.ErrWindowedSuggestionsUnavailable
		}
		// A day's projection may later be rebuilt in another zone. The
		// authenticated source reference retains this revision's original
		// day boundaries independently of that mutable projection zone.
		window, err = noteDayWindow(ref.Day, snapshot.Zone)
		if err != nil || window.start.Unix() != ref.Start || window.end.Unix() != ref.End {
			midnight, parseErr := time.Parse("2006-01-02", ref.Day)
			offset := midnight.Unix() - ref.Start
			if parseErr != nil || offset < -24*60*60 || offset > 24*60*60 {
				return notes.ErrWindowedSuggestionsUnavailable
			}
			zone := time.FixedZone("Recorded local day", int(offset))
			window = noteSourceDay{date: ref.Day, start: time.Unix(ref.Start, 0).In(zone), end: time.Unix(ref.End, 0).In(zone)}
		}
		if window.start.Format("2006-01-02") != ref.Day || capturedAt.Before(window.start) || !capturedAt.Before(window.end) {
			return notes.ErrWindowedSuggestionsUnavailable
		}
		return nil
	})
	return window.start, window.end, err
}

// Older revisions did not record their local day. An exact, source-linked
// user change at the authenticated capture instant can still establish it,
// provided no other candidate day has the same evidence. Date filtering keeps
// the snapshot reads bounded even when a source has many reverse links.
func (s *Store) legacyNoteSourceDayReader(r bolt.Reader, sourceID string, capturedAt time.Time) (noteSourceDay, error) {
	encoded, found, err := s.readIndexValueReader(r, todaySourceNamespace, sourceID, 2048)
	defer clear(encoded)
	if err != nil {
		return noteSourceDay{}, err
	}
	var dates []string
	if found && (json.Unmarshal(encoded, &dates) != nil || len(dates) > maxTodaySourceDates) {
		return noteSourceDay{}, ErrCorrupt
	}
	for i, date := range dates {
		if !validTodayDate(date) || i > 0 && dates[i-1] >= date {
			return noteSourceDay{}, ErrCorrupt
		}
	}
	minimum := capturedAt.UTC().Add(-48 * time.Hour).Format("2006-01-02")
	maximum := capturedAt.UTC().Add(48 * time.Hour).Format("2006-01-02")
	day, _ := time.Parse("2006-01-02", minimum)
	for ; day.Format("2006-01-02") <= maximum; day = day.AddDate(0, 0, 1) {
		date := day.Format("2006-01-02")
		found, err := s.readTodaySourceOverflow(r, sourceID, date)
		if err != nil {
			return noteSourceDay{}, err
		}
		if found {
			i := sort.SearchStrings(dates, date)
			if i == len(dates) || dates[i] != date {
				dates = append(dates, "")
				copy(dates[i+1:], dates[i:])
				dates[i] = date
			}
		}
	}
	var selected noteSourceDay
	for _, date := range dates {
		if date < minimum || date > maximum {
			continue
		}
		b, found, err := s.readIndexValueReader(r, todayNamespace, date, today.MaxSnapshotBytes)
		if err != nil {
			return noteSourceDay{}, err
		}
		if !found {
			return noteSourceDay{}, ErrCorrupt
		}
		var snapshot today.Snapshot
		err = json.Unmarshal(b, &snapshot)
		clear(b)
		if err != nil || snapshot.Validate() != nil || snapshot.Date != date || !hasSource(snapshot.SourceIDs, sourceID) {
			return noteSourceDay{}, ErrCorrupt
		}
		for _, change := range snapshot.RecentChanges {
			if change.Origin != today.ChangeOriginUser || !change.At.Equal(capturedAt) || len(change.SourceIDs) != 1 || change.SourceIDs[0] != sourceID {
				continue
			}
			window, err := noteDayWindow(date, snapshot.Zone)
			if err != nil || capturedAt.Before(window.start) || !capturedAt.Before(window.end) || selected.date != "" && selected.date != date {
				return noteSourceDay{}, notes.ErrWindowedSuggestionsUnavailable
			}
			selected = window
		}
	}
	if selected.date == "" {
		return noteSourceDay{}, notes.ErrWindowedSuggestionsUnavailable
	}
	return selected, nil
}
