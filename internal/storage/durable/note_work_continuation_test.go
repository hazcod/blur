package durable

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
)

func TestPendingNoteWorkContinuesAndRetiresAcrossYears(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x77)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic continued note work", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 130; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(0, 0, i)); err != nil {
			t.Fatalf("day %d: %v", i, err)
		}
	}
	var all []notes.PendingWork
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Items...)
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(all) != 130 {
		t.Fatalf("got %d receipts, want 130", len(all))
	}
	var late notes.PendingWork
	for _, item := range all {
		if item.Date == "2020-05-09" {
			late = item
		}
	}
	if late.Date == "" {
		t.Fatal("missing overflow day")
	}
	run := strings.Repeat("a", 32)
	if applied, err := s.MarkNoteWorkFailed(ctx, late, run, 0); err != nil || !applied {
		t.Fatalf("mark late receipt: %t %v", applied, err)
	}
	if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(0, 0, 129)); err != nil {
		t.Fatal(err)
	}
	if err := s.AcknowledgeNoteWork(ctx, late); err != nil {
		t.Fatal(err)
	}
	latest, found, err := s.RetryNoteWork(ctx, source.ContentID(), late.Date)
	if err != nil || !found || latest.Generation != late.Generation+1 {
		t.Fatalf("stale completion removed or lost new receipt: %+v %t %v", latest, found, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	doc, found, err := s.GetNoteDocument(ctx, source.ContentID())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	updated, err := s.UpdateNoteDocumentForProcessing(ctx, doc.ID, doc.Revision, "Synthetic updated continued note", first.AddDate(0, 0, 130))
	if err != nil {
		t.Fatal(err)
	}
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.SourceID == source.ContentID() {
				t.Fatal("retired work remained visible")
			}
			if item.SourceID != updated.SourceID {
				t.Fatal("unrelated work returned")
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if err := s.DeleteNoteDocument(ctx, updated.ID, updated.Revision); err != nil {
		t.Fatal(err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("erasure left pending work: %+v %v", page, err)
	}
}

func TestPendingNoteWorkLargeErasureResumes(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x78)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic multi-year work", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(1900, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 130; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(i, 0, 0)); err != nil {
			t.Fatalf("year %d: %v", i, err)
		}
	}
	// A revision must fail atomically if the old receipt set cannot be retired
	// inside the bounded transaction; it must never erase only a prefix.
	doc, found, err := s.GetNoteDocument(ctx, source.ContentID())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	_, err = s.UpdateNoteDocumentForProcessing(ctx, doc.ID, doc.Revision, "Synthetic attempted update", first.AddDate(130, 0, 0))
	if !errors.Is(err, ErrTransactionBudget) {
		t.Fatalf("large atomic retirement should fail safely: %v", err)
	}
	current, found, err := s.GetNoteDocument(ctx, doc.ID)
	if err != nil || !found || current.Revision != doc.Revision || current.SourceID != doc.SourceID {
		t.Fatalf("failed retirement changed the document head: %+v %t %v", current, found, err)
	}
	remaining := 0
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		remaining += len(page.Items)
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if remaining != 130 {
		t.Fatalf("failed retirement removed a receipt prefix: %d", remaining)
	}
	stop := errors.New("interrupted")
	steps := 0
	err = s.deleteSourceStaged(ctx, source.ContentID(), func() error {
		steps++
		if steps == 145 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("expected interruption: %v", err)
	}
	journal, found, err := s.readSourceErasureLocked(ctx)
	if err != nil || !found || journal.Phase != 7 {
		t.Fatalf("interruption did not exercise work-record erasure: %+v %t %v", journal, found, err)
	}
	if _, err := s.PendingNoteWork(ctx, "", 1); !errors.Is(err, ErrDeletionPending) {
		t.Fatalf("unfinished work erasure did not fence reads: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("resumed deletion left work: %+v %v", page, err)
	}
}
