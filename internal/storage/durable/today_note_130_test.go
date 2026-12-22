package durable

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestRepeatedNoteSavesSurvive130Dates(t *testing.T) {
	for _, processing := range []bool{false, true} {
		t.Run(map[bool]string{false: "save", true: "save_and_process"}[processing], func(t *testing.T) {
			t.Setenv("TZ", "UTC")
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x84), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic repeated saved note", notes.MaxNoteBytes)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			for i := 0; i < 130; i++ {
				if processing {
					err = s.SaveNoteForProcessing(ctx, source, start.AddDate(0, 0, i))
				} else {
					err = s.SaveNote(ctx, source, start.AddDate(0, 0, i))
				}
				if err != nil {
					t.Fatalf("save %d: %v", i+1, err)
				}
			}
		})
	}
}

func TestOverflowReceiptFailureRollsBackTodayAndSighting(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x87), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic rollback", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 130; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(0, 0, i)); err != nil {
			t.Fatal(err)
		}
	}
	at := first.AddDate(0, 0, 100)
	date := at.Format("2006-01-02")
	if err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		bucket, err := tx.noteWorkBucketLocked(source.ContentID(), date)
		if err != nil {
			return err
		}
		defer clear(bucket.key)
		if !bucket.found || bucket.namespace != noteWorkYearNamespace {
			return ErrCorrupt
		}
		bucket.record.Items[bucket.index].Generation = ^uint64(0)
		return tx.writeNoteWorkBucketLocked(bucket)
	}); err != nil {
		t.Fatal(err)
	}
	before, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	rejected := at.Add(time.Minute)
	if err := s.SaveNoteForProcessing(ctx, source, rejected); err == nil {
		t.Fatalf("expected overflow failure: %v", err)
	}
	after, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found || !reflect.DeepEqual(before, after) {
		t.Fatalf("failed save changed Today: %v %v", found, err)
	}
	if _, found, err := s.ObservationSightingAt(ctx, source.ContentID(), rejected, rejected.Add(time.Nanosecond)); err != nil || found {
		t.Fatalf("failed save changed sighting: %v %v", found, err)
	}
	count := 0
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		count += len(page.Items)
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if count != 130 {
		t.Fatalf("failed save changed receipt count: %d", count)
	}
}

func TestSchema21LegacyReceiptsMigrateAndEraseWithOverflow(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x86)
	fixture := writeProcessingSchemaVersion(t, path, key, 21)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := &Store{state: state}
	if err := legacy.readIdentityWithSchemaLimit(ctx, 21); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 64; i++ {
		if err := legacy.SaveNoteForProcessing(ctx, fixture.note, first.AddDate(0, 0, i)); err != nil {
			t.Fatalf("legacy day %d: %v", i, err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for i := 64; i < 130; i++ {
		if err := s.SaveNoteForProcessing(ctx, fixture.note, first.AddDate(0, 0, i)); err != nil {
			t.Fatalf("overflow day %d: %v", i, err)
		}
	}
	for _, day := range []int{0, 129} {
		item, found, err := s.RetryNoteWork(ctx, fixture.note.ContentID(), first.AddDate(0, 0, day).Format("2006-01-02"))
		if err != nil || !found {
			t.Fatalf("receipt %d missing: %v %v", day, found, err)
		}
		if err := s.AcknowledgeNoteWork(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	stop := errors.New("interrupted")
	steps := 0
	err = s.deleteSourceStaged(ctx, fixture.note.ContentID(), func() error {
		steps++
		if steps == 75 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("deletion did not interrupt: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetObservation(ctx, fixture.note.ContentID()); err != nil || found {
		t.Fatalf("deleted note retained: %v %v", found, err)
	}
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.SourceID == fixture.note.ContentID() {
				t.Fatal("receipt survived deletion")
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	for i := 0; i < 130; i++ {
		row, found, err := s.GetTodaySnapshot(ctx, first.AddDate(0, 0, i).Format("2006-01-02"))
		if err != nil || found && hasSource(row.SourceIDs, fixture.note.ContentID()) {
			t.Fatalf("source remains on day %d: %v %v", i, found, err)
		}
	}
}

func TestAnswerSourceErasureAcross130Dates(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x85), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic original question source", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNote(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	question := notes.Proposal{ID: "synthetic-question", Kind: notes.Question, Text: "Who owns the project?", SourceID: source.ContentID(), CreatedAt: at}
	if err := s.SaveProposals(ctx, source.ContentID(), []notes.Proposal{question}); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerQuestion(ctx, at.Format("2006-01-02"), question.ID, "Synthetic answer", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	base, found, err := s.GetTodaySnapshot(ctx, at.Format("2006-01-02"))
	if err != nil || !found || len(base.Questions) != 1 || base.Questions[0].AnswerSourceID == "" {
		t.Fatalf("answer fixture missing: found=%v err=%v", found, err)
	}
	answerID := base.Questions[0].AnswerSourceID
	for i := 1; i < 130; i++ {
		row := base.Clone()
		row.GeneratedAt = at.AddDate(0, 0, i)
		row.Date = row.GeneratedAt.Format("2006-01-02")
		if err := s.PutTodaySnapshot(ctx, row); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	if err := s.DeleteObservationRecord(ctx, answerID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 130; i++ {
		date := at.AddDate(0, 0, i).Format("2006-01-02")
		row, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || !found || len(row.Questions) != 0 || hasSource(row.SourceIDs, answerID) || !hasSource(row.SourceIDs, source.ContentID()) {
			t.Fatalf("answer erasure failed on %s: found=%v err=%v", date, found, err)
		}
	}
}
