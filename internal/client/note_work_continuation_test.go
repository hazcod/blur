package client

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
)

func TestBackgroundNoteScansPastFailedLegacyIntoYearWork(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, _, _ := noteProcessingFixture(t)
	ctx := context.Background()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic continued note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 65; i++ {
		if err := store.SaveNoteForProcessing(ctx, source, first.AddDate(0, 0, i)); err != nil {
			t.Fatalf("day %d: %v", i, err)
		}
	}
	page, err := store.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 64 || page.Next == "" {
		t.Fatalf("legacy page: %+v %v", page, err)
	}
	run := strings.Repeat("a", 32)
	for _, item := range page.Items {
		if applied, err := store.MarkNoteWorkFailed(ctx, item, run, 0); err != nil || !applied {
			t.Fatal(applied, err)
		}
	}
	extractor := &trackingNoteExtractor{started: make(chan string, 1)}
	service := notes.NewService(store, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	life, cancel := context.WithCancel(c.lifeCtx)
	w := &noteProcessingWorker{client: c, ctx: life, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), completed: make(map[noteProcessingKey]bool), failed: make(map[noteProcessingKey]bool), failureRun: run, capacityGeneration: 1, status: NoteProcessingStatus{State: "idle"}}
	c.noteProcessingMu.Lock()
	c.noteProcessing = w
	c.noteProcessingMu.Unlock()
	go w.run()
	c.resumeNoteProcessing()
	select {
	case id := <-extractor.started:
		if id != source.ContentID() {
			t.Fatal("wrong source")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("eligible year record was starved")
	}
	date := first.AddDate(0, 0, 64).Format("2006-01-02")
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		snapshot, found, err := store.GetTodaySnapshot(ctx, date)
		if err != nil || !found {
			t.Fatal(found, err)
		}
		if len(snapshot.TodoCandidates) > 0 {
			candidate := snapshot.TodoCandidates[0]
			if len(candidate.SourceIDs) != 1 || candidate.SourceIDs[0] != source.ContentID() {
				t.Fatal("overflow suggestion lost its source")
			}
			break
		}
		select {
		case <-c.NoteProcessingChanges():
		case <-deadline.C:
			t.Fatalf("no overflow suggestion; status=%+v", c.NoteProcessingStatus())
		}
	}
}
