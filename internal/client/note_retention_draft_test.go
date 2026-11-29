package client

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/retention"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/durable"
)

func TestEmptyRetentionSweepPreservesNewUnsavedNoteDraft(t *testing.T) {
	ctx := context.Background()
	c, store, _ := todayTaskClient(t)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := retention.NewService(store, deleter)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureDays(ctx, 30); err != nil {
		t.Fatal(err)
	}
	app := &meetingOperationTestApp{posted: make(chan func(), 64)}
	d := &desktop{app: app, client: c, page: "Ask", tokens: themePalette(false)}
	const draft = "Several hours of new, unsaved writing"
	d.noteUI.open, d.noteUI.draft = true, draft
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	svc.SetBeforeSweep(c.NotifyMemoryChanging)
	svc.SetAfterSweep(c.NotifyMemoryStable)
	removed, err := svc.RunNow(ctx, time.Now())
	if err != nil || removed != 0 {
		t.Fatal("fixture unexpectedly removed memory", removed, err)
	}
	if !d.noteUI.open || d.noteUI.draft != draft {
		t.Fatal("empty retention sweep discarded new authored writing")
	}
	// Explicit navigation/discard still clears the draft.
	d.invalidateNoteDocumentView()
	if d.noteUI.open || d.noteUI.draft != "" {
		t.Fatal("explicit discard retained draft")
	}
}

func TestEmptyRetentionSweepPreservesSavedNoteEdit(t *testing.T) {
	ctx := context.Background()
	c, store, _ := todayTaskClient(t)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := retention.NewService(store, deleter)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureDays(ctx, 30); err != nil {
		t.Fatal(err)
	}
	saved, err := c.CreateNoteDocument(ctx, "Original saved note")
	if err != nil {
		t.Fatal(err)
	}
	app := &meetingOperationTestApp{posted: make(chan func(), 64)}
	d := &desktop{app: app, client: c, page: "Ask", tokens: themePalette(false)}
	const draft = "Original saved note with hours of unsaved edits"
	d.noteUI.open, d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = true, saved, saved.SourceID, draft
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	svc.SetBeforeSweepWithCutoff(c.NotifyMemoryChangingRetention)
	svc.SetAfterSweep(c.NotifyMemoryStable)
	removed, err := svc.RunNow(ctx, time.Now())
	if err != nil || removed != 0 {
		t.Fatal("fixture unexpectedly removed memory", removed, err)
	}
	if !d.noteUI.open || d.noteUI.draft != draft || d.noteUI.document.ID != saved.ID {
		t.Fatal("empty retention sweep discarded saved-note edits")
	}
}

func TestRetentionNoteSourceTimestampCannotBeBackdated(t *testing.T) {
	ctx := context.Background()
	c, store, _ := todayTaskClient(t)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := retention.NewService(store, deleter)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureDays(ctx, 30); err != nil {
		t.Fatal(err)
	}
	saved, err := c.CreateNoteDocument(ctx, "Sensitive saved note")
	if err != nil {
		t.Fatal(err)
	}
	observation, found, err := store.GetObservation(ctx, saved.SourceID)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	var storeErr *storage.StoreError
	if err := store.PutObservationAt(ctx, observation, time.Now().Add(-31*24*time.Hour)); !errors.As(err, &storeErr) || storeErr.Code != storage.Duplicate {
		t.Fatalf("existing note source timestamp could be overwritten: %v", err)
	}
	d := &desktop{app: &meetingOperationTestApp{posted: make(chan func(), 64)}, client: c, page: "Ask", tokens: themePalette(false)}
	d.noteUI.open, d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = true, saved, saved.SourceID, "Sensitive saved note with edits"
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	svc.SetBeforeSweepWithCutoff(c.NotifyMemoryChangingRetention)
	svc.SetAfterSweep(c.NotifyMemoryStable)
	removed, err := svc.RunNow(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 || !d.noteUI.open || d.noteUI.draft != "Sensitive saved note with edits" {
		t.Fatal("backdated duplicate changed retention authority or lost the editor")
	}
}

func TestRetentionPreservesRecentEditedNoteWhileRemovingOtherMemory(t *testing.T) {
	ctx := context.Background()
	c, store, _ := todayTaskClient(t)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := retention.NewService(store, deleter)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureDays(ctx, 30); err != nil {
		t.Fatal(err)
	}
	saved, err := c.CreateNoteDocument(ctx, "Current saved note")
	if err != nil {
		t.Fatal(err)
	}
	old, err := capture.SanitizeObservation("editor.app", "work.example", "Old unrelated memory.", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, old, time.Now().Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	d := &desktop{app: &meetingOperationTestApp{posted: make(chan func(), 64)}, client: c, page: "Ask", tokens: themePalette(false)}
	const draft = "Current saved note with unsaved edit"
	d.noteUI.open, d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = true, saved, saved.SourceID, draft
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	svc.SetBeforeSweepWithCutoff(c.NotifyMemoryChangingRetention)
	svc.SetAfterSweep(c.NotifyMemoryStable)
	removed, err := svc.RunNow(ctx, time.Now())
	if err != nil || removed != 1 || !d.noteUI.open || d.noteUI.document.ID != saved.ID || d.noteUI.draft != draft {
		t.Fatalf("retention lost the recent edit: removed=%d open=%t err=%v", removed, d.noteUI.open, err)
	}
	updated, err := c.UpdateNoteDocument(ctx, saved.ID, saved.Revision, d.noteUI.draft)
	if err != nil || updated.Text != draft {
		t.Fatalf("preserved draft could not be saved: %+v %v", updated, err)
	}
}

func TestRetentionHidesExpiredNoteEditAndOverlappingDeletion(t *testing.T) {
	ctx := context.Background()
	c, store, _ := todayTaskClient(t)
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.WithDeletion(deleter)
	svc, err := retention.NewService(store, deleter)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureDays(ctx, 30); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	expired, err := store.CreateNoteDocument(ctx, "Expired private note", now.Add(-31*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	d := &desktop{app: &meetingOperationTestApp{posted: make(chan func(), 64)}, client: c, page: "Ask", tokens: themePalette(false)}
	d.noteUI.open, d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = true, expired, expired.SourceID, "Expired private note with edits"
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	svc.SetBeforeSweepWithCutoff(c.NotifyMemoryChangingRetention)
	svc.SetAfterSweep(c.NotifyMemoryStable)
	removed, err := svc.RunNow(ctx, now)
	if err != nil || removed != 1 || d.noteUI.open || d.noteUI.draft != "" || d.noteUI.document.Text != "" {
		t.Fatalf("expired note remained visible: removed=%d open=%t err=%v", removed, d.noteUI.open, err)
	}
	fresh, err := c.CreateNoteDocument(ctx, "Another private note")
	if err != nil {
		t.Fatal(err)
	}
	d.noteUI.open, d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = true, fresh, fresh.SourceID, "Another private note with edits"
	c.NotifyMemoryChangingRetention(now.Add(-30 * 24 * time.Hour))
	if !d.noteUI.open || d.noteUI.draft == "" {
		t.Fatal("scoped retention failed to preserve recent edit")
	}
	if err := c.DeleteNoteDocument(ctx, fresh.ID, fresh.Revision); err != nil {
		t.Fatal(err)
	}
	if d.noteUI.open || d.noteUI.draft != "" || d.noteUI.document.Text != "" {
		t.Fatal("overlapping unscoped deletion did not hide the editor")
	}
	c.NotifyMemoryStable()
}

func TestRetentionRestoresDraftSuspendedByVoiceRecap(t *testing.T) {
	c := NewClient(nil)
	d := &desktop{app: &meetingOperationTestApp{posted: make(chan func(), 64)}, client: c, page: "Ask", tokens: themePalette(false)}
	d.memoryUI.recap.resumeEditor = true
	d.noteUI.draft = "A draft suspended behind a voice recap"
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	c.NotifyMemoryChangingRetention(time.Now().Add(-30 * 24 * time.Hour))
	defer c.NotifyMemoryStable()
	if !d.noteUI.open || d.noteUI.draft != "A draft suspended behind a voice recap" || d.memoryUI.recap.resumeEditor {
		t.Fatal("retention lost the suspended draft")
	}
}

func TestRetentionPreservesEditorDuringInFlightSave(t *testing.T) {
	ctx := context.Background()
	c, _, _ := todayTaskClient(t)
	saved, err := c.CreateNoteDocument(ctx, "Saved before edit")
	if err != nil {
		t.Fatal(err)
	}
	d := &desktop{app: &meetingOperationTestApp{posted: make(chan func(), 64)}, client: c, page: "Ask", tokens: themePalette(false)}
	token := new(noteDocumentSaveToken)
	d.noteUI.open, d.noteUI.saving, d.noteUI.saveToken = true, true, token
	d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = saved, saved.SourceID, "Saved before edit with unsaved changes"
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	c.NotifyMemoryChangingRetention(time.Now().Add(-30 * 24 * time.Hour))
	defer c.NotifyMemoryStable()
	if !d.noteUI.open || !d.noteUI.saving || d.noteUI.saveToken != token || d.noteUI.draft != "Saved before edit with unsaved changes" {
		t.Fatal("retention discarded an in-flight save's editor")
	}
}

type retentionBlockedNoteReader struct {
	*durable.Store
	started chan struct{}
	release chan struct{}
}

func (s *retentionBlockedNoteReader) GetNoteDocument(ctx context.Context, id string) (notes.Document, bool, error) {
	close(s.started)
	select {
	case <-s.release:
	case <-ctx.Done():
		return notes.Document{}, false, ctx.Err()
	}
	return s.Store.GetNoteDocument(ctx, id)
}

func TestRetentionCancelledInFlightSaveKeepsDraft(t *testing.T) {
	ctx := context.Background()
	c, store, _ := todayTaskClient(t)
	saved, err := c.CreateNoteDocument(ctx, "Saved before concurrent sweep")
	if err != nil {
		t.Fatal(err)
	}
	blocked := &retentionBlockedNoteReader{Store: store, started: make(chan struct{}), release: make(chan struct{})}
	c.data = blocked
	app := &meetingOperationTestApp{posted: make(chan func(), 64)}
	d := &desktop{app: app, client: c, page: "Ask", tokens: themePalette(false)}
	d.noteUI.open, d.noteUI.document, d.noteUI.sourceID, d.noteUI.draft = true, saved, saved.SourceID, "Saved before concurrent sweep with new edits"
	c.SetMemoryInvalidator(d.invalidateMemoryViews)
	c.SetMemoryRetentionInvalidator(d.invalidateMemoryViewsForRetention)
	d.saveNoteDocument()
	select {
	case <-blocked.started:
	case <-time.After(10 * time.Second):
		t.Fatal("save did not start")
	}
	c.NotifyMemoryChangingRetention(time.Now().Add(-30 * 24 * time.Hour))
	close(blocked.release)
	finishNoteDocumentWork(t, app, d)
	c.NotifyMemoryStable()
	if !d.noteUI.open || d.noteUI.draft != "Saved before concurrent sweep with new edits" || !strings.Contains(d.noteUI.status, "Memory changed") {
		t.Fatalf("interrupted save lost its draft: %+v", d.noteUI)
	}
}
