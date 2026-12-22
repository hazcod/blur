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

func fixtureManualNote(id string, n int) meetings.Record {
	noteID := fmt.Sprintf("note-%04d", n)
	return meetings.Record{Key: id + "/note/" + noteID, Kind: meetings.UserNote, SessionID: id, Note: meetings.ManualNoteInput{ID: noteID, At: time.Duration(n) * time.Second, Text: fmt.Sprintf("Saved annotation number %d.", n)}}
}

func allManualSources(t *testing.T, s *Store, id string) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	var cursor meetings.ManualNoteCursor
	for {
		page, err := s.MeetingManualNotes(context.Background(), id, cursor, 7)
		if err != nil || page.IndexingPending {
			t.Fatalf("manual page: %+v %v", page, err)
		}
		for _, row := range page.Records {
			if seen[row.SourceID] || row.Record.Kind != meetings.UserNote || row.Record.Note.Text == "" {
				t.Fatalf("duplicate or invalid note: %+v", row)
			}
			seen[row.SourceID] = true
		}
		if !page.More {
			return seen
		}
		if page.Next.After == "" || page.Next == cursor {
			t.Fatal("non-advancing manual cursor", page.Next)
		}
		cursor = page.Next
	}
}

func TestMeetingManualIndexPaginationAndErasure(t *testing.T) {
	ctx := context.Background()
	s, path, key := meetingStore(t)
	m := titleFixtureMeeting("manual-index", "Planning")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	var receipts []meetings.Receipt
	for i := 0; i < 25; i++ {
		r, err := s.Append(ctx, fixtureManualNote(m.ID, i))
		if err != nil {
			t.Fatal(err)
		}
		receipts = append(receipts, r)
	}
	if pending, err := s.MeetingManualIndexPending(ctx); err != nil || pending {
		t.Fatal("new store needs backfill", pending, err)
	}
	if got := allManualSources(t, s, m.ID); len(got) != len(receipts) {
		t.Fatal("lost notes", len(got))
	}
	page, err := s.MeetingManualNotes(ctx, m.ID, meetings.ManualNoteCursor{}, 1)
	if err != nil || !page.More {
		t.Fatal(page, err)
	}
	other := titleFixtureMeeting("other-manual", "Other")
	if err := s.PutMeeting(ctx, other, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MeetingManualNotes(ctx, m.ID, page.Next, 1); !errors.Is(err, meetings.ErrManualNoteCursorChanged) {
		t.Fatal("cursor ignored mutation", err)
	}
	page, err = s.MeetingManualNotes(ctx, m.ID, meetings.ManualNoteCursor{}, 1)
	if err != nil || !page.More {
		t.Fatal(page, err)
	}
	if _, err := s.MeetingManualNotes(ctx, other.ID, page.Next, 1); !errors.Is(err, meetings.ErrInvalid) {
		t.Fatal("cursor accepted another recording", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if _, err := s.MeetingManualNotes(ctx, m.ID, page.Next, 1); !errors.Is(err, meetings.ErrInvalid) && !errors.Is(err, meetings.ErrManualNoteCursorChanged) {
		t.Fatal("cursor survived reopen", err)
	}
	if err := s.DeleteObservationRecord(ctx, receipts[8].SourceID); err != nil {
		t.Fatal(err)
	}
	if got := allManualSources(t, s, m.ID); len(got) != 24 || got[receipts[8].SourceID] {
		t.Fatal("deleted annotation remains", got)
	}
	if n := countPostings(t, s, kindMeetingManual); n != 24 {
		t.Fatal("source erasure left postings", n)
	}
	if err := s.DeleteMeeting(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if n := countPostings(t, s, kindMeetingManual); n != 0 {
		t.Fatal("meeting erasure left postings", n)
	}
}

func TestMeetingManualSchemaElevenBackfillsAndResumes(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x97)
	writeSchemaVersionFixture(t, path, key, 11)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(ctx, 11); err != nil {
		t.Fatal(err)
	}
	m := titleFixtureMeeting("legacy-manual", "Quasar")
	if err := old.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	var records []meetings.Record
	for i := 0; i < 120; i++ {
		records = append(records, fixtureMeetingFinal(m.ID, fmt.Sprintf("legacy-%03d", i), "Recorded discussion."))
	}
	seedMeetingRecords(t, old, m.ID, records)
	receipt, err := old.Append(ctx, fixtureManualNote(m.ID, 1))
	if err != nil {
		t.Fatal(err)
	}
	erased, err := old.Append(ctx, fixtureManualNote(m.ID, 3))
	if err != nil {
		t.Fatal(err)
	}
	// Construct the actual schema-11 shape, before manual-note postings exist.
	if err := old.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		if err := tx.deletePosting(meetingManualPostings, m.ID, receipt.SourceID); err != nil {
			return err
		}
		if err := tx.deleteMeetingManualDatePostings(m.ID, receipt.SourceID); err != nil {
			return err
		}
		if err := tx.deletePosting(meetingManualPostings, m.ID, erased.SourceID); err != nil {
			return err
		}
		if err := tx.deleteMeetingManualDatePostings(m.ID, erased.SourceID); err != nil {
			return err
		}
		return tx.deleteIndexValueLocked(meetingManualMetaNS, meetingManualCursorID)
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
		t.Fatal("interrupted upgrade opened store")
	}
	if !errors.Is(err, ErrMigration) {
		t.Fatal("interrupted upgrade", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("interrupted upgrade changed memory")
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := s.MeetingManualIndexPending(ctx); err != nil || !pending {
		t.Fatal("legacy index not pending", pending, err)
	}
	if page, err := s.MeetingManualNotes(ctx, m.ID, meetings.ManualNoteCursor{}, 7); err != nil || !page.IndexingPending || len(page.Records) != 0 {
		t.Fatal("partial index claimed complete", page, err)
	}
	if more, err := s.IndexPendingMeetingManualNotes(ctx, 1); err != nil || !more {
		t.Fatal("first checkpoint", more, err)
	}
	if err := s.DeleteObservationRecord(ctx, erased.SourceID); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.IndexPendingMeetingManualNotes(cancelled, 1); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel ignored", err)
	}
	added, err := s.Append(ctx, fixtureManualNote(m.ID, 2))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	for {
		more, err := s.IndexPendingMeetingManualNotes(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	got := allManualSources(t, s, m.ID)
	if len(got) != 2 || !got[receipt.SourceID] || !got[added.SourceID] || got[erased.SourceID] {
		t.Fatal("legacy or concurrent note lost", got)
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
	if err := older.readIdentityWithSchemaLimit(ctx, 11); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatal("schema-11 reader accepted manual index", err)
	}
	if err := older.Close(); err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("older reader mutated store")
	}
}

func TestMeetingManualBackfillBoundsEmptyMeetingCatalog(t *testing.T) {
	ctx := context.Background()
	s, _, _ := meetingStore(t)
	defer func(close func() error) { _ = close() }(s.Close)
	for i := 0; i < meetingManualBackfillRows+12; i++ {
		if err := s.PutMeeting(ctx, titleFixtureMeeting(fmt.Sprintf("empty-%d", i), "Planning"), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.deleteIndexValueLocked(meetingManualMetaNS, meetingManualCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	if more, err := s.IndexPendingMeetingManualNotes(ctx, 1); err != nil || !more {
		t.Fatal("empty catalog was not checkpointed", more, err)
	}
	if more, err := s.IndexPendingMeetingManualNotes(ctx, 1); err != nil || more {
		t.Fatal("empty catalog did not finish", more, err)
	}
}

func TestMeetingManualBackfillPagesDenseAnnotations(t *testing.T) {
	ctx := context.Background()
	s, _, _ := meetingStore(t)
	defer func(close func() error) { _ = close() }(s.Close)
	m := titleFixtureMeeting("dense-manual", "Planning")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	var records []meetings.Record
	for i := 0; i < meetingManualBackfillRows*2+5; i++ {
		records = append(records, fixtureManualNote(m.ID, i))
	}
	receipts := seedMeetingRecords(t, s, m.ID, records)
	if err := s.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.deleteIndexValueLocked(meetingManualMetaNS, meetingManualCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		more, err := s.IndexPendingMeetingManualNotes(ctx, 1)
		if err != nil {
			t.Fatalf("dense checkpoint %d: %v", i, err)
		}
		if !more {
			break
		}
		if i > 5 {
			t.Fatal("dense backfill did not progress")
		}
	}
	got := allManualSources(t, s, m.ID)
	if len(got) != len(receipts) {
		t.Fatalf("dense annotation count = %d, want %d", len(got), len(receipts))
	}
}

func TestMeetingManualIndexRejectsForeignSource(t *testing.T) {
	ctx := context.Background()
	s, _, _ := meetingStore(t)
	defer func(close func() error) { _ = close() }(s.Close)
	for _, id := range []string{"manual-a", "manual-b"} {
		if err := s.PutMeeting(ctx, titleFixtureMeeting(id, "Planning"), 0); err != nil {
			t.Fatal(err)
		}
	}
	receipt, err := s.Append(ctx, fixtureManualNote("manual-b", 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.putPosting(meetingManualPostings, "manual-a", receipt.SourceID)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MeetingManualNotes(ctx, "manual-a", meetings.ManualNoteCursor{}, 5); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("foreign annotation accepted: %v", err)
	}
}
