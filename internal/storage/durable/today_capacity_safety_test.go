package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
)

// This is a regression for the current schema's bounded format. When the
// format is replaced, replace the failed-save assertion with continuation
// coverage; never weaken the rollback and interruption checks.
func TestTodayCapacityFailureRollsBackAndErasureResumes(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xb4)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic daily repeated note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < maxTodaySourceDates; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(0, 0, i)); err != nil {
			t.Fatalf("save day %d: %v", i+1, err)
		}
	}
	rejected := first.AddDate(0, 0, maxTodaySourceDates)
	if err := s.SaveNoteForProcessing(ctx, source, rejected); err == nil {
		t.Fatal("expected the current bounded reverse index to reject day 65")
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != maxTodaySourceDates {
		t.Fatalf("failed save changed pending work: %d %v", len(page.Items), err)
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, rejected.Format("2006-01-02"))
	if err != nil || found {
		t.Fatalf("failed save published Today: %+v %t %v", snapshot, found, err)
	}
	visit, found, err := s.ObservationSightingAt(ctx, source.ContentID(), rejected, rejected.Add(time.Nanosecond))
	if err != nil || found {
		t.Fatalf("failed save published a sighting: %v %t %v", visit, found, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != maxTodaySourceDates {
		t.Fatalf("work did not survive reopening: %d %v", len(page.Items), err)
	}
	stop := errors.New("synthetic interruption")
	steps := 0
	err = s.deleteSourceStaged(ctx, source.ContentID(), func() error {
		steps++
		if steps == 8 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("erasure did not interrupt after committed steps: %v", err)
	}
	if _, _, err := s.GetTodaySnapshot(ctx, first.Format("2006-01-02")); !errors.Is(err, ErrDeletionPending) {
		t.Fatalf("unfinished deletion did not fence reads: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetObservation(ctx, source.ContentID()); err != nil || found {
		t.Fatalf("source survived resumed erasure: %t %v", found, err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("resumed erasure left work: %+v %v", page, err)
	}
	for i := 0; i < maxTodaySourceDates; i++ {
		date := first.AddDate(0, 0, i).Format("2006-01-02")
		snapshot, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || found && hasSource(snapshot.SourceIDs, source.ContentID()) {
			t.Fatalf("resumed erasure left source on %s: %t %v", date, found, err)
		}
	}
}
