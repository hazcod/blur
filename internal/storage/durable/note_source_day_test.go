package durable

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/today"
)

func TestSavedNoteWindowSurvivesReopenAndRevisionErasure(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x76)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)
	first, err := s.CreateNoteDocument(ctx, "A saved note about the release.", at)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "America/New_York")
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	start, end, err := s.SavedNoteWindow(ctx, first.SourceID)
	if err != nil || start.Format("2006-01-02") != "2026-03-29" || start.Location().String() != "Europe/Brussels" || end.Sub(start) != 23*time.Hour || at.Before(start) || !at.Before(end) {
		t.Fatalf("original DST day did not survive reopening: %v %v %v", start, end, err)
	}
	second, err := s.UpdateNoteDocument(ctx, first.ID, first.Revision, "A changed note about the release.", at.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SavedNoteWindow(ctx, first.SourceID); !errors.Is(err, notes.ErrSourceUnavailable) {
		t.Fatalf("retired revision retained a usable window: %v", err)
	}
	if _, _, err := s.SavedNoteWindow(ctx, second.SourceID); err != nil {
		t.Fatalf("new revision has no saved day: %v", err)
	}
	if err := s.DeleteNoteDocument(ctx, second.ID, second.Revision); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SavedNoteWindow(ctx, second.SourceID); err == nil {
		t.Fatal("erased revision retained a usable window")
	}
}

func TestLegacyNoteWithoutRecordedDayDoesNotGuess(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x77), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "A legacy note.", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetNoteDocument(ctx, source.ContentID()); err != nil || !found {
		t.Fatal(found, err)
	}
	if _, _, err := s.SavedNoteWindow(ctx, source.ContentID()); !errors.Is(err, notes.ErrWindowedSuggestionsUnavailable) {
		t.Fatalf("missing historical day was guessed: %v", err)
	}
}

func TestLegacyNoteDayUsesUnambiguousOriginalChange(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x78), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "A note saved before day receipts.", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNote(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	// Model an existing encrypted source reference from before day receipts.
	if err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.putIndexValueLocked(noteDocumentSourceNS, source.ContentID(), mustJSON(noteDocumentSource{ID: source.ContentID(), Revision: 1}))
	}); err != nil {
		t.Fatal(err)
	}
	other, err := today.Build(today.Input{Date: "2026-11-21", Zone: "America/New_York", GeneratedAt: at, GenerationID: "other-day", Evidence: []today.Evidence{{SourceID: source.ContentID(), At: at, Change: "Referenced note"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutTodaySnapshot(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "America/New_York")
	start, _, err := s.SavedNoteWindow(ctx, source.ContentID())
	if err != nil || start.Format("2006-01-02") != "2026-11-22" || start.Location().String() != "Europe/Brussels" {
		t.Fatalf("original source-linked change was not used: %v %v", start, err)
	}
	other.RecentChanges[0].Origin = today.ChangeOriginUser
	if err := s.PutTodaySnapshot(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SavedNoteWindow(ctx, source.ContentID()); !errors.Is(err, notes.ErrWindowedSuggestionsUnavailable) {
		t.Fatalf("ambiguous historical days were accepted: %v", err)
	}
}

func TestNoteSourceDayFitsLegacySourceReader(t *testing.T) {
	ref := noteDocumentSource{ID: strings.Repeat("a", 64), Revision: (1 << 48) - 1, Day: "1677-09-21", Start: -9223372037, End: -9223285637}
	encoded, err := json.Marshal(ref)
	if err != nil || len(encoded) > 160 {
		t.Fatalf("extended source reference exceeds older reader limit: bytes=%d err=%v", len(encoded), err)
	}
	var legacy struct {
		ID       string `json:"id"`
		Revision uint64 `json:"revision"`
	}
	if err := json.Unmarshal(encoded, &legacy); err != nil || legacy.ID != ref.ID || legacy.Revision != ref.Revision {
		t.Fatalf("older reader cannot read source reference: %+v %v", legacy, err)
	}
}
