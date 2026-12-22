package durable

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestMeetingManualDateCoverPartitionsUTCSourceDays(t *testing.T) {
	zone := time.FixedZone("west", -8*60*60)
	for _, tc := range []struct{ start, end time.Time }{
		{time.Date(2024, 1, 31, 23, 30, 0, 0, zone), time.Date(2024, 3, 2, 1, 0, 0, 0, zone)},
		{time.Date(2023, 12, 31, 9, 0, 0, 0, time.UTC), time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		{time.Date(1700, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2250, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		forms := meetingManualDateCover("meeting", tc.start, tc.end)
		set := map[string]bool{}
		for _, form := range forms {
			if set[form] {
				t.Fatalf("duplicate bucket %q", form)
			}
			set[form] = true
		}
		first := tc.start.UTC()
		first = time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.UTC)
		for day := first; day.Before(tc.end); day = day.AddDate(0, 0, 1) {
			matches := 0
			for _, form := range meetingManualDateForms("meeting", day) {
				if set[form] {
					matches++
				}
			}
			if matches != 1 {
				t.Fatalf("%s belongs to %d buckets", day, matches)
			}
		}
	}
}

func TestMeetingManualDateIndexBoundsPagesAndErases(t *testing.T) {
	ctx := context.Background()
	s, path, key := meetingStore(t)
	m := titleFixtureMeeting("dated-manual", "Planning")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	ids := map[string]bool{}
	var erased string
	for i := 0; i < 35; i++ {
		note := fixtureManualNote(m.ID, i)
		note.Note.At = 0
		note.Note.RecordedAt = day.Add(time.Duration(i) * time.Minute)
		receipt, err := s.Append(ctx, note)
		if err != nil {
			t.Fatal(err)
		}
		ids[receipt.SourceID] = true
		if i == 17 {
			erased = receipt.SourceID
		}
	}
	other := fixtureManualNote(m.ID, 99)
	other.Note.At = 0
	other.Note.RecordedAt = day.Add(-time.Hour)
	wrong, err := s.Append(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	var cursor meetings.ManualNoteTimeCursor
	seen := map[string]bool{}
	for {
		page, err := s.MeetingManualNotesInScope(ctx, m.ID, day.Add(10*time.Minute), day.Add(30*time.Minute), cursor, 7)
		if err != nil || page.IndexingPending {
			t.Fatal(page, err)
		}
		for _, row := range page.Records {
			if seen[row.SourceID] || !ids[row.SourceID] || row.Record.Note.RecordedAt.Before(day.Add(10*time.Minute)) || !row.Record.Note.RecordedAt.Before(day.Add(30*time.Minute)) {
				t.Fatal("invalid scoped note", row)
			}
			seen[row.SourceID] = true
		}
		if !page.More {
			break
		}
		if page.Next == cursor || page.Next.Query == "" {
			t.Fatal("non-advancing time cursor", page)
		}
		cursor = page.Next
	}
	if len(seen) != 20 || !seen[erased] || seen[wrong.SourceID] {
		t.Fatal("time scope lost or admitted notes", len(seen))
	}
	page, err := s.MeetingManualNotesInScope(ctx, m.ID, day, day.Add(24*time.Hour), meetings.ManualNoteTimeCursor{}, 1)
	if err != nil || !page.More {
		t.Fatal(page, err)
	}
	if _, err := s.MeetingManualNotesInScope(ctx, m.ID, day, day.Add(2*24*time.Hour), page.Next, 1); !errors.Is(err, meetings.ErrInvalid) {
		t.Fatal("cursor accepted changed scope", err)
	}
	if err := s.DeleteObservationRecord(ctx, erased); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MeetingManualNotesInScope(ctx, m.ID, day, day.Add(24*time.Hour), page.Next, 1); !errors.Is(err, meetings.ErrManualNoteCursorChanged) {
		t.Fatal("cursor ignored deletion", err)
	}
	if n := countPostings(t, s, kindMeetingManualDate); n != 35*3 {
		t.Fatal("source erasure left date postings", n)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if err := s.DeleteMeeting(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if n := countPostings(t, s, kindMeetingManualDate); n != 0 {
		t.Fatal("meeting erasure left date postings", n)
	}
}

func TestMeetingManualDateIndexContinuesAcrossEmptyBuckets(t *testing.T) {
	ctx := context.Background()
	s, _, _ := meetingStore(t)
	defer func(close func() error) { _ = close() }(s.Close)
	m := titleFixtureMeeting("long-date-range", "Planning")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	note := fixtureManualNote(m.ID, 1)
	note.Note.At = 0
	note.Note.RecordedAt = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	receipt, err := s.Append(ctx, note)
	if err != nil {
		t.Fatal(err)
	}
	start, end := time.Date(1900, 2, 2, 1, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var cursor meetings.ManualNoteTimeCursor
	found := false
	for i := 0; i < 10; i++ {
		page, err := s.MeetingManualNotesInScope(ctx, m.ID, start, end, cursor, 4)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range page.Records {
			found = found || row.SourceID == receipt.SourceID
		}
		if !page.More {
			if !found {
				t.Fatal("range scan lost late note")
			}
			return
		}
		if page.Next == cursor || page.Next.Query == "" {
			t.Fatal("empty bucket page failed to advance", page)
		}
		cursor = page.Next
	}
	t.Fatal("range scan did not finish", fmt.Sprint(cursor))
}

func TestMeetingManualDateIndexRejectsForeignSource(t *testing.T) {
	ctx := context.Background()
	s, _, _ := meetingStore(t)
	defer func(close func() error) { _ = close() }(s.Close)
	for _, id := range []string{"dated-a", "dated-b"} {
		if err := s.PutMeeting(ctx, titleFixtureMeeting(id, "Planning"), 0); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	note := fixtureManualNote("dated-b", 1)
	note.Note.At, note.Note.RecordedAt = 0, day.Add(time.Hour)
	receipt, err := s.Append(ctx, note)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.putPosting(meetingManualDatePostings, meetingManualDateForms("dated-a", day)[2], receipt.SourceID)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MeetingManualNotesInScope(ctx, "dated-a", day, day.Add(24*time.Hour), meetings.ManualNoteTimeCursor{}, 5); !errors.Is(err, ErrCorrupt) {
		t.Fatal("foreign date posting was trusted", err)
	}
}

func TestMeetingManualDateSchemaTwelveUpgradeAndBackfill(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x98)
	writeSchemaVersionFixture(t, path, key, 12)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(ctx, 12); err != nil {
		t.Fatal(err)
	}
	m := titleFixtureMeeting("legacy-date", "Quasar planning")
	if err := old.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	note := fixtureManualNote(m.ID, 1)
	note.Note.At = 0
	note.Note.RecordedAt = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	receipt, err := old.Append(ctx, note)
	if err != nil {
		t.Fatal(err)
	}
	// Restore the schema-12 layout: the original manual index is complete,
	// while the time-bucket postings and their independent cursor do not exist.
	if err := old.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		if err := tx.deleteMeetingManualDatePostings(m.ID, receipt.SourceID); err != nil {
			return err
		}
		if err := tx.deleteIndexValueLocked(meetingManualMetaNS, meetingManualCursorID); err != nil {
			return err
		}
		return tx.putIndexValueLocked(meetingManualMetaNS, "backfill", mustJSON(meetingManualBackfill{Complete: true}))
	}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
	if opened != nil {
		_ = opened.Close()
		t.Fatal("interrupted upgrade opened memory")
	}
	if !errors.Is(err, ErrMigration) {
		t.Fatal("interrupted upgrade", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("interrupted upgrade mutated memory")
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	page, err := s.MeetingManualNotesInScope(ctx, m.ID, day, day.Add(24*time.Hour), meetings.ManualNoteTimeCursor{}, 5)
	if err != nil || !page.IndexingPending || len(page.Records) != 0 {
		t.Fatal("old archive did not expose pending date backfill", page, err)
	}
	oldPage, err := s.MeetingManualNotes(ctx, m.ID, meetings.ManualNoteCursor{}, 5)
	if err != nil || !oldPage.IndexingPending || len(oldPage.Records) != 1 || oldPage.Records[0].SourceID != receipt.SourceID {
		t.Fatal("original manual index unavailable during backfill", oldPage, err)
	}
	if more, err := s.IndexPendingMeetingManualNotes(ctx, 32); err != nil || more {
		t.Fatal("date backfill failed", more, err)
	}
	page, err = s.MeetingManualNotesInScope(ctx, m.ID, day, day.Add(24*time.Hour), meetings.ManualNoteTimeCursor{}, 5)
	if err != nil || page.IndexingPending || len(page.Records) != 1 || page.Records[0].SourceID != receipt.SourceID || page.Records[0].Record.Note.Text != note.Note.Text {
		t.Fatal("legacy note was not indexed", page, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state, err = newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	older := &Store{state: state}
	if err := older.readIdentityWithSchemaLimit(ctx, 12); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatal("schema-12 reader admitted date-index store", err)
	}
	if err := older.Close(); err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("schema-12 reader mutated new memory")
	}
}
