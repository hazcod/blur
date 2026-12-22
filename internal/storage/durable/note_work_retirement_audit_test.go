package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestLargeNoteRevisionRetiresWorkAtomicallyAndSurvivesReopen(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x88)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	// Freeze the maintenance worker so the persisted marker and unprocessed
	// buckets survive the close, as if the process crashed after commit.
	s.state.noteRetirementStop.Do(func() { close(s.state.noteRetirementDone) })
	<-s.state.noteRetirementStopped
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic multi-year saved note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(1900, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 130; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(i, 0, 0)); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("legacy receipt missing: %+v %v", page, err)
	}
	oldReceipt := page.Items[0]
	doc, found, err := s.GetNoteDocument(ctx, source.ContentID())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	updated, err := s.UpdateNoteDocumentForProcessing(ctx, doc.ID, doc.Revision, "Synthetic revised note", first.AddDate(130, 0, 0))
	if err != nil {
		t.Fatalf("large revision failed: %v", err)
	}
	if current, found, err := s.GetNoteDocument(ctx, doc.ID); err != nil || !found || current.SourceID != updated.SourceID {
		t.Fatalf("head mismatch: %+v %v %v", current, found, err)
	}
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.SourceID == source.ContentID() {
				t.Fatal("old receipt remained visible")
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if err := s.AcknowledgeNoteWork(ctx, oldReceipt); err != nil {
		t.Fatal(err)
	}
	applied, err := s.MarkNoteWorkFailed(ctx, oldReceipt, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 0)
	if err != nil || applied {
		t.Fatalf("stale failure wrote: %v %v", applied, err)
	}
	if _, found, err := s.RetryNoteWork(ctx, source.ContentID(), oldReceipt.Date); err != nil || found {
		t.Fatalf("retired work retried: %v %v", found, err)
	}
	if err := s.SaveNoteForProcessing(ctx, source, first.AddDate(131, 0, 0)); !errors.Is(err, notes.ErrSourceUnavailable) {
		t.Fatalf("retired source requeued: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	current, found, err := s.GetNoteDocument(ctx, doc.ID)
	if err != nil || !found || current.SourceID != updated.SourceID {
		t.Fatalf("reopen head: %+v %v %v", current, found, err)
	}
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.SourceID == source.ContentID() {
				t.Fatal("old receipt visible after reopen")
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	// A committed retirement journal must also physically drain after reopen,
	// even when note processing is disabled and nobody reads the work queue.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var retired bool
		err := s.view(ctx, func(r bolt.Reader) error {
			var e error
			retired, e = s.noteWorkRetiredReader(r, source.ContentID())
			return e
		})
		if err != nil {
			t.Fatal(err)
		}
		if !retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retirement did not resume after reopen")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.DeleteNoteDocument(ctx, updated.ID, updated.Revision); err != nil {
		t.Fatalf("document erasure: %v", err)
	}
}

func TestNoteRevisionConcurrentOldSourceCannotRequeueAfterCommit(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s := openReplicaTestStore(t)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic concurrent old note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := s.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	doc, found, err := s.GetNoteDocument(ctx, source.ContentID())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	start := make(chan struct{})
	result := make(chan error, 1)
	go func() { <-start; result <- s.SaveNoteForProcessing(ctx, source, at.AddDate(0, 0, 1)) }()
	close(start)
	updated, err := s.UpdateNoteDocumentForProcessing(ctx, doc.ID, doc.Revision, "Synthetic new concurrent note", at.AddDate(0, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil && !errors.Is(err, notes.ErrSourceUnavailable) {
		t.Fatalf("concurrent save: %v", err)
	}
	if err := s.SaveNoteForProcessing(ctx, source, at.AddDate(0, 0, 3)); !errors.Is(err, notes.ErrSourceUnavailable) {
		t.Fatalf("retired source was requeued: %v", err)
	}
	for cursor := ""; ; {
		page, err := s.PendingNoteWork(ctx, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.SourceID == source.ContentID() {
				t.Fatal("old work visible")
			}
			if item.SourceID != updated.SourceID {
				t.Fatal("unexpected work")
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
}

func TestNoteRetirementRollsBackWithRevision(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s := openReplicaTestStore(t)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic rollback note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := s.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	err = s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		if err := tx.retireNoteWorkLocked(source.ContentID()); err != nil {
			return err
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("rollback: %v", err)
	}
	page, err := s.PendingNoteWork(ctx, "", 8)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != source.ContentID() {
		t.Fatalf("rollback hid accepted work: %+v %v", page, err)
	}
}

func TestNoteDocumentErasureWhileRetirementPausedAllowsFreshSaveAfterReopen(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x89)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	s.state.noteRetirementStop.Do(func() { close(s.state.noteRetirementDone) })
	<-s.state.noteRetirementStopped
	old, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic erase then fresh note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := s.SaveNoteForProcessing(ctx, old, at.AddDate(0, 0, i)); err != nil {
			t.Fatal(err)
		}
	}
	doc, found, err := s.GetNoteDocument(ctx, old.ContentID())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	updated, err := s.UpdateNoteDocumentForProcessing(ctx, doc.ID, doc.Revision, "Synthetic retired edit", at.AddDate(0, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteNoteDocument(ctx, updated.ID, updated.Revision); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetObservation(ctx, old.ContentID()); err != nil || found {
		t.Fatalf("old source survived erase: %v %v", found, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var retired bool
		err := s.view(ctx, func(r bolt.Reader) error {
			var e error
			retired, e = s.noteWorkRetiredReader(r, old.ContentID())
			return e
		})
		if err != nil {
			t.Fatal(err)
		}
		if !retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retirement marker survived cleanup")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.SaveNoteForProcessing(ctx, old, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("fresh save rejected: %v", err)
	}
	page, err := s.PendingNoteWork(ctx, "", 8)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != old.ContentID() {
		t.Fatalf("fresh work erased or missing: %+v %v", page, err)
	}
}

func TestNoteRetirementSchema22UpgradePreservesPendingWork(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x8a)
	writeSchemaVersionFixture(t, path, key, 22)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(ctx, 22); err != nil {
		t.Fatal(err)
	}
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic schema 22 pending note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := old.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	page, err := s.PendingNoteWork(ctx, "", 8)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != source.ContentID() {
		t.Fatalf("migration lost pending work: %+v %v", page, err)
	}
	doc, found, err := s.GetNoteDocument(ctx, source.ContentID())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	updated, err := s.UpdateNoteDocumentForProcessing(ctx, doc.ID, doc.Revision, "Synthetic schema 23 edit", at.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if updated.SourceID == source.ContentID() {
		t.Fatal("revision did not change source")
	}
	if err := s.readIdentityWithSchemaLimit(ctx, 22); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("old reader admitted retirement: %v", err)
	}
}
