package durable

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/today"
)

func TestNoteWorkRefreshesEvictedRepeatedSave(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xb1)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic repeated note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := s.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("first work: %+v %v", page, err)
	}
	if err := s.AcknowledgeNoteWork(ctx, page.Items[0]); err != nil {
		t.Fatal(err)
	}
	// The first repeat has a pending receipt; subsequent repeats eventually
	// evict its explicit save event from the bounded Today projection.
	for i := 1; i <= today.MaxChanges+1; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("repeat %d: %v", i, err)
		}
		if i == 1 {
			page, err = s.PendingNoteWork(ctx, "", 1)
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("repeat work: %+v %v", page, err)
			}
		}
	}
	stale := page.Items[0]
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("pending work: %+v %v", page, err)
	}
	got := page.Items[0]
	if got.At.Equal(stale.At) {
		t.Fatalf("receipt still points to evicted save %s", got.At)
	}
	if err := s.AcknowledgeNoteWork(ctx, stale); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(remaining.Items) != 1 || remaining.Items[0].ReceiptID != got.ReceiptID || remaining.Items[0].Generation != got.Generation {
		t.Fatalf("stale acknowledgement removed refreshed work: %+v %v", remaining, err)
	}
	proposal := notes.Proposal{ID: "synthetic-task", Kind: notes.Task, Text: "Follow up", SourceID: source.ContentID(), CreatedAt: got.At}
	if err := s.SaveProposalsForSighting(ctx, source.ContentID(), []notes.Proposal{proposal}, got.At, got.Start, got.End); err != nil {
		t.Fatalf("refreshed receipt cannot publish: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || !page.Items[0].At.Equal(got.At) {
		t.Fatalf("refreshed work did not survive reopen: %+v %v", page, err)
	}
	if err := s.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("erasure left work: %+v %v", page, err)
	}
}

func TestNoteWorkKeepsOriginalSaveAfterEventEviction(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xb2), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic original saved note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i <= today.MaxChanges; i++ {
		if err := s.SaveNoteForProcessing(ctx, source, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || !page.Items[0].At.Equal(at) {
		t.Fatalf("original work was rebound despite its independent source receipt: %+v %v", page, err)
	}
	item := page.Items[0]
	proposal := notes.Proposal{ID: "original-task", Kind: notes.Task, Text: "Follow up", SourceID: source.ContentID(), CreatedAt: at}
	if err := s.SaveProposalsInWindow(ctx, source.ContentID(), []notes.Proposal{proposal}, item.Start, item.End); err != nil {
		t.Fatalf("original receipt cannot publish: %v", err)
	}
}

func TestNoteWorkDoesNotRebindToAnEvictedBackdatedSave(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xb3), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic backdated repeated note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := s.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("first work: %+v %v", page, err)
	}
	if err := s.AcknowledgeNoteWork(ctx, page.Items[0]); err != nil {
		t.Fatal(err)
	}
	repeat := at.Add(time.Minute)
	if err := s.SaveNoteForProcessing(ctx, source, repeat); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= today.MaxChanges+1; i++ {
		if err := s.SaveNote(ctx, source, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	// This newly accepted occurrence is older than the bounded projection's
	// retained changes, so it cannot authenticate a replacement receipt.
	if err := s.SaveNoteForProcessing(ctx, source, at.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || !page.Items[0].At.Equal(repeat) {
		t.Fatalf("work adopted an unavailable event: %+v %v", page, err)
	}
}
