package durable

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/today"
)

type zoneChangeExtractor struct {
	started chan struct{}
	release chan struct{}
}

type sameDayExtractor struct{}

func (sameDayExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	return []notes.Proposal{{Kind: notes.Task, Text: "Review " + source.Text()}}, nil
}

func (e zoneChangeExtractor) Extract(ctx context.Context, _ capture.SanitizedObservation) ([]notes.Proposal, error) {
	close(e.started)
	select {
	case <-e.release:
		return []notes.Proposal{{Kind: notes.Task, Text: "Send the report"}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A Finder-launched process can call its location "Local" while Today already
// uses the machine's IANA zone. Rejecting those names loses an ordinary save.
func TestUserNoteSavesIntoCanonicalTodayWithLocalAlias(t *testing.T) {
	for _, tc := range []struct {
		zone, instant, date string
		offset              int
	}{
		{"Europe/Brussels", "2026-11-22T01:20:00Z", "2026-11-22", 3600},
		{"Europe/Brussels", "2026-10-25T23:30:00Z", "2026-10-26", 3600},
		{"Asia/Kathmandu", "2026-11-21T20:00:00Z", "2026-11-22", 20700},
	} {
		t.Run(tc.zone+tc.date, func(t *testing.T) {
			t.Setenv("TZ", tc.zone)
			previousLocal := time.Local
			time.Local = time.FixedZone("Local", tc.offset)
			t.Cleanup(func() { time.Local = previousLocal })
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x72), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			at, err := time.Parse(time.RFC3339, tc.instant)
			if err != nil {
				t.Fatal(err)
			}
			prior, err := capture.SanitizeObservation("com.apple.TextEdit", "fixture.local", "Prior saved context for the daily recap.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutObservationAt(ctx, prior, at.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			snapshot, err := today.Build(today.Input{Date: tc.date, Zone: tc.zone, GeneratedAt: at.Add(-time.Minute), GenerationID: "canonical-existing-day", Evidence: []today.Evidence{{SourceID: prior.ContentID(), At: at.Add(-time.Minute), Change: "Prior saved context"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutTodaySnapshot(ctx, snapshot); err != nil {
				t.Fatal(err)
			}
			const text = "Blur acceptance note — Copper Harbor review is Monday. Reference amber 9136."
			result, err := notes.NewService(s, nil, func() time.Time { return at }).AddReceipt(ctx, text)
			if err != nil {
				t.Fatalf("basic note save failed beside canonical Today zone %s: %v", tc.zone, err)
			}
			original, found, err := s.GetObservation(ctx, result.SourceID)
			if err != nil || !found || original.Text() != text {
				t.Fatalf("durable note missing after save: found=%t err=%v", found, err)
			}
			got, found, err := s.GetTodaySnapshot(ctx, tc.date)
			if err != nil || !found || got.Zone != tc.zone || len(got.SourceIDs) != 2 || !got.GeneratedAt.Equal(at) {
				t.Fatalf("note changed calendar provenance or lost source: %+v %t %v", got, found, err)
			}
		})
	}
}

func TestReviewLegacyLocalTodayAllowsNewNote(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	old := time.Local
	time.Local = time.FixedZone("Local", 3600)
	t.Cleanup(func() { time.Local = old })
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x73), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Existing note saved by the prior build.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, source, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	snapshot, err := today.Build(today.Input{Date: "2026-11-22", Zone: "Local", GeneratedAt: at.Add(-time.Minute), GenerationID: "legacy-local-note", Evidence: []today.Evidence{{SourceID: source.ContentID(), At: at.Add(-time.Minute), Change: "Existing note"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutTodaySnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := notes.NewService(s, nil, func() time.Time { return at }).AddReceipt(ctx, "A new ordinary note after upgrading the application."); err != nil {
		t.Fatalf("legacy Local snapshot blocks note save: %v", err)
	}
}

func TestNotesOnSameLocalDateSurviveTimeZoneChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x79)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	firstAt := time.Date(2026, 11, 22, 21, 30, 0, 0, time.UTC)
	first, err := notes.NewService(s, nil, func() time.Time { return firstAt }).AddReceipt(ctx, "TODO: First city task")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "America/New_York")
	secondAt := time.Date(2026, 11, 23, 1, 30, 0, 0, time.UTC)
	second, err := notes.NewService(s, nil, func() time.Time { return secondAt }).AddReceipt(ctx, "TODO: Second city task")
	if err != nil {
		t.Fatalf("note save failed after time-zone change: %v", err)
	}
	if second.Processing != notes.ProcessingDeterministic {
		t.Fatalf("new note suggestions unavailable: %+v", second)
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || !found || len(snapshot.TodoCandidates) != 2 || len(snapshot.SourceIDs) != 2 {
		t.Fatalf("same-date notes were lost: found=%t candidates=%d sources=%d err=%v", found, len(snapshot.TodoCandidates), len(snapshot.SourceIDs), err)
	}
	for _, item := range []struct {
		source string
		at     time.Time
	}{{first.SourceID, firstAt}, {second.SourceID, secondAt}} {
		start, end, err := s.SavedNoteWindow(ctx, item.source)
		if err != nil || start.Format("2006-01-02") != "2026-11-22" || item.at.Before(start) || !item.at.Before(end) {
			t.Fatalf("note lost its local-day provenance: %s %v %v %v", item.source, start, end, err)
		}
		processed, err := notes.NewService(s, sameDayExtractor{}, nil).ProcessSavedNote(ctx, item.source)
		if err != nil || processed.Processing != notes.ProcessingModel {
			t.Fatalf("background processing lost a note's original day: %+v %v", processed, err)
		}
	}
	snapshot, found, err = s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || !found || len(snapshot.TodoCandidates) != 4 {
		t.Fatalf("model suggestions did not survive the zone change: found=%t candidates=%d err=%v", found, len(snapshot.TodoCandidates), err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	snapshot, found, err = s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || !found || len(snapshot.TodoCandidates) != 4 {
		t.Fatalf("same-date notes did not survive reopen: found=%t candidates=%d err=%v", found, len(snapshot.TodoCandidates), err)
	}
}

func TestNoteEditOnSameLocalDateAfterTimeZoneChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x7a), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	firstAt := time.Date(2026, 11, 22, 21, 30, 0, 0, time.UTC)
	first, err := s.CreateNoteDocument(ctx, "TODO: Old city task", firstAt)
	if err != nil {
		t.Fatal(err)
	}
	service := notes.NewService(s, nil, nil)
	if _, err := service.ProcessSavedNoteReceipt(ctx, first.SourceID); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "America/New_York")
	secondAt := time.Date(2026, 11, 23, 1, 30, 0, 0, time.UTC)
	second, err := s.UpdateNoteDocument(ctx, first.ID, first.Revision, "TODO: Updated city task", secondAt)
	if err != nil {
		t.Fatalf("note edit failed after travel: %v", err)
	}
	if _, err := service.ProcessSavedNoteReceipt(ctx, second.SourceID); err != nil {
		t.Fatal(err)
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].Text != "Updated city task" || snapshot.TodoCandidates[0].SourceIDs[0] != second.SourceID {
		t.Fatalf("edited note's suggestions were not refreshed: %+v %v", snapshot.TodoCandidates, err)
	}
	if _, _, err := s.SavedNoteWindow(ctx, first.SourceID); err != notes.ErrSourceUnavailable {
		t.Fatalf("old revision still available after edit: %v", err)
	}
}

func TestSavedNoteRecoveryKeepsOriginalDayAfterTimeZoneChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x74), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "TODO: Send the report", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNote(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	// A different day's projection can also reference the same source. The
	// recovery must not silently attach a suggestion to that other day.
	other, err := today.Build(today.Input{Date: "2026-11-21", Zone: "America/New_York", GeneratedAt: at, GenerationID: "other-day", Evidence: []today.Evidence{{SourceID: source.ContentID(), At: at, Change: "Referenced note"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutTodaySnapshot(ctx, other); err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, zone)
	t.Setenv("TZ", "America/New_York")
	result, err := notes.NewService(s, nil, nil).ProcessSavedNoteReceiptInWindow(ctx, source.ContentID(), start, start.AddDate(0, 0, 1))
	if err != nil || result.Processing != notes.ProcessingDeterministic {
		t.Fatalf("recovery failed after zone change: %+v %v", result, err)
	}
	if len(result.Proposals) != 1 {
		t.Fatalf("missing replay proposal: %+v", result)
	}
	proposal := result.Proposals[0]
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	otherStart := time.Date(2026, 11, 21, 0, 0, 0, 0, newYork)
	if err := s.SaveProposalsInWindow(ctx, source.ContentID(), []notes.Proposal{proposal}, otherStart, otherStart.AddDate(0, 0, 1)); err == nil {
		t.Fatal("a different local day sharing the source was accepted")
	}
	if err := s.SaveProposalsInWindow(ctx, source.ContentID(), []notes.Proposal{proposal}, start.Add(time.Hour), start.AddDate(0, 0, 1)); err == nil {
		t.Fatal("storage accepted a window that did not match the saved local day")
	}
	proposal.CreatedAt = proposal.CreatedAt.Add(time.Minute)
	if err := s.SaveProposalsInWindow(ctx, source.ContentID(), []notes.Proposal{proposal}, start, start.AddDate(0, 0, 1)); err == nil {
		t.Fatal("storage accepted a forged capture time")
	}
	original, _, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || len(original.TodoCandidates) != 1 || original.TodoCandidates[0].Text != "Send the report" {
		t.Fatalf("original day did not receive suggestion: %+v %v", original.TodoCandidates, err)
	}
	other, _, err = s.GetTodaySnapshot(ctx, "2026-11-21")
	if err != nil || len(other.TodoCandidates) != 0 {
		t.Fatalf("suggestion was written to the current-zone day: %+v %v", other.TodoCandidates, err)
	}
	original.Zone = "Local"
	original.GeneratedAt = time.Date(2026, 11, 22, 12, 0, 0, 0, time.Local)
	if err := s.PutTodaySnapshot(ctx, original); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProposalsInWindow(ctx, source.ContentID(), result.Proposals, start, start.AddDate(0, 0, 1)); err != notes.ErrWindowedSuggestionsUnavailable {
		t.Fatalf("legacy zone was accepted as historical time zone: %v", err)
	}
}

func TestBackgroundNoteProcessingKeepsOriginalDayAfterTimeZoneChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx, cancel := context.WithCancel(context.Background())
	path, key := durableTestPath(t), durableTestKey(t, 0x75)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = s.Close() }()
	at := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	extractor := zoneChangeExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := notes.NewService(s, extractor, func() time.Time { return at })
	receipt, err := service.AddReceipt(ctx, "I should send the report.")
	if err != nil {
		t.Fatal(err)
	}
	other, err := today.Build(today.Input{Date: "2026-11-21", Zone: "America/New_York", GeneratedAt: at, GenerationID: "other-day", Evidence: []today.Evidence{{SourceID: receipt.SourceID, At: at, Change: "Referenced note"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutTodaySnapshot(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	service = notes.NewService(s, extractor, nil)
	done := make(chan error, 1)
	go func() { _, err := service.ProcessSavedNote(ctx, receipt.SourceID); done <- err }()
	select {
	case <-extractor.started:
	case <-time.After(10 * time.Second):
		t.Fatal("model extraction did not start")
	}
	t.Setenv("TZ", "America/New_York")
	close(extractor.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	original, _, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || len(original.TodoCandidates) != 1 || original.TodoCandidates[0].Text != "Send the report" {
		t.Fatalf("model result missing from original day: %+v %v", original.TodoCandidates, err)
	}
	other, _, err = s.GetTodaySnapshot(ctx, "2026-11-21")
	if err != nil || len(other.TodoCandidates) != 0 {
		t.Fatalf("model result appeared on current-zone day: %+v %v", other.TodoCandidates, err)
	}
}

func TestSynchronousNoteProcessingKeepsSaveDayAfterTimeZoneChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx, cancel := context.WithCancel(context.Background())
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x7b), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = s.Close() }()
	at := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	text := "I should send the report."
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", text, notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	extractor := zoneChangeExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := notes.NewService(s, extractor, func() time.Time { return at })
	done := make(chan notes.Result, 1)
	errors := make(chan error, 1)
	go func() { result, err := service.Add(ctx, text); done <- result; errors <- err }()
	select {
	case <-extractor.started:
	case <-time.After(10 * time.Second):
		t.Fatal("model extraction did not start")
	}
	other, err := today.Build(today.Input{Date: "2026-11-21", Zone: "America/New_York", GeneratedAt: at, GenerationID: "other-day", Evidence: []today.Evidence{{SourceID: source.ContentID(), At: at, Change: "Referenced note"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutTodaySnapshot(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "America/New_York")
	close(extractor.release)
	result := <-done
	if err := <-errors; err != nil || result.Processing != notes.ProcessingModel {
		t.Fatalf("synchronous processing failed: %+v %v", result, err)
	}
	original, _, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || len(original.TodoCandidates) != 1 || original.TodoCandidates[0].Text != "Send the report" {
		t.Fatalf("model result missing from saved day: %+v %v", original.TodoCandidates, err)
	}
	other, _, err = s.GetTodaySnapshot(ctx, "2026-11-21")
	if err != nil || len(other.TodoCandidates) != 0 {
		t.Fatalf("model result appeared on current-zone day: %+v %v", other.TodoCandidates, err)
	}
}

func TestSynchronousNoteProcessingCannotRestoreDeletedSource(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx, cancel := context.WithCancel(context.Background())
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x7e), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = s.Close() }()
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	text := "I should send the report."
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", text, notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	extractor := zoneChangeExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := notes.NewService(s, extractor, func() time.Time { return at })
	done := make(chan notes.Result, 1)
	errors := make(chan error, 1)
	go func() { result, err := service.Add(ctx, text); done <- result; errors <- err }()
	select {
	case <-extractor.started:
	case <-time.After(10 * time.Second):
		t.Fatal("model extraction did not start")
	}
	if err := s.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	close(extractor.release)
	result := <-done
	if err := <-errors; err != nil || result.Processing != notes.ProcessingSuggestionsUnavailable {
		t.Fatalf("deletion did not invalidate the model result: %+v %v", result, err)
	}
	if _, found, err := s.GetObservation(ctx, source.ContentID()); err != nil || found {
		t.Fatalf("deleted source was restored: found=%t err=%v", found, err)
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || found && len(snapshot.TodoCandidates) != 0 {
		t.Fatalf("deleted source produced suggestions: %+v %v", snapshot.TodoCandidates, err)
	}
}

func TestRepeatedNoteSavesKeepSuggestionsOnEachSaveDay(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x7c), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	firstAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	secondAt := firstAt.Add(24 * time.Hour)
	first, err := notes.NewService(s, nil, func() time.Time { return firstAt }).AddReceipt(ctx, "TODO: Repeated note task")
	if err != nil {
		t.Fatal(err)
	}
	second, err := notes.NewService(s, nil, func() time.Time { return secondAt }).AddReceipt(ctx, "TODO: Repeated note task")
	if err != nil || second.SourceID != first.SourceID || second.Processing != notes.ProcessingDeterministic {
		t.Fatalf("repeated note save failed: %+v %v", second, err)
	}
	for _, date := range []string{"2026-11-20", "2026-11-21"} {
		snapshot, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].Text != "Repeated note task" {
			t.Fatalf("repeated suggestion missing on %s: found=%t %+v %v", date, found, snapshot.TodoCandidates, err)
		}
	}
}

func TestRepeatedSynchronousNoteUsesItsOwnSaveDayAfterTimeZoneChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx, cancel := context.WithCancel(context.Background())
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x7d), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = s.Close() }()
	text := "I should send the report."
	firstAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	first, err := notes.NewService(s, nil, func() time.Time { return firstAt }).AddReceipt(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	secondAt := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	extractor := zoneChangeExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := notes.NewService(s, extractor, func() time.Time { return secondAt })
	done := make(chan notes.Result, 1)
	errors := make(chan error, 1)
	go func() { result, err := service.Add(ctx, text); done <- result; errors <- err }()
	select {
	case <-extractor.started:
	case <-time.After(10 * time.Second):
		t.Fatal("model extraction did not start")
	}
	other, err := today.Build(today.Input{Date: "2026-11-21", Zone: "America/New_York", GeneratedAt: secondAt, GenerationID: "other-day", Evidence: []today.Evidence{{SourceID: first.SourceID, At: secondAt, Change: "Referenced note"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutTodaySnapshot(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "America/New_York")
	close(extractor.release)
	result := <-done
	if err := <-errors; err != nil || result.SourceID != first.SourceID || result.Processing != notes.ProcessingModel {
		t.Fatalf("repeat processing failed: %+v %v", result, err)
	}
	day, _, err := s.GetTodaySnapshot(ctx, "2026-11-22")
	if err != nil || len(day.TodoCandidates) != 1 || day.TodoCandidates[0].Text != "Send the report" {
		t.Fatalf("repeat result missing from its save day: %+v %v", day.TodoCandidates, err)
	}
	other, _, err = s.GetTodaySnapshot(ctx, "2026-11-21")
	if err != nil || len(other.TodoCandidates) != 0 {
		t.Fatalf("repeat result appeared on another day: %+v %v", other.TodoCandidates, err)
	}
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	wrongStart := time.Date(2026, 11, 21, 0, 0, 0, 0, zone)
	proposal := notes.Proposal{ID: "forged-sighting", Kind: notes.Task, Text: "Do not misplace", SourceID: first.SourceID, CreatedAt: secondAt}
	if err := s.SaveProposalsForSighting(ctx, first.SourceID, []notes.Proposal{proposal}, secondAt, wrongStart, wrongStart.AddDate(0, 0, 1)); err == nil {
		t.Fatal("unrelated day with a source reference was accepted as the save day")
	}
	proposal.CreatedAt = secondAt.Add(time.Minute)
	start, end, _, err := s.NoteSaveWindow(ctx, first.SourceID, secondAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProposalsForSighting(ctx, first.SourceID, []notes.Proposal{proposal}, proposal.CreatedAt, start, end); err == nil {
		t.Fatal("a sighting that was never saved was accepted")
	}
}
