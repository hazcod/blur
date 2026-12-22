package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/search"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestExactMeetingSearchUsesAuthenticatedSegmentStartOrFinalization(t *testing.T) {
	ctx := context.Background()
	s, path, key := meetingStore(t)
	start := time.Date(2026, 11, 20, 23, 59, 59, 500000000, time.UTC)
	m := fixtureMeeting("midnight-index")
	m.StartedAt = start
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	r := fixtureMeetingFinal(m.ID, "segment", "Cobalt deployment owner is Mira.")
	r.Event.Start, r.Event.End = 0, time.Second
	receipt, err := s.Append(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	spoof, err := capture.SanitizeObservation(meetingAppID, "forged.meeting.local", "Cobalt deployment owner is Mallory.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, spoof, start); err != nil {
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
	day := start.Truncate(24 * time.Hour)
	q := search.ExactQuery{Terms: []string{"cobalt"}, AppID: meetingAppID, CapturedStart: day, CapturedEnd: day.Add(24 * time.Hour), TopK: 1, MaxRows: 100, MaxBytes: search.MaxIndexBytes, MeetingInterval: true}
	page, err := s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].SourceID != receipt.SourceID || !page.Hits[0].CapturedAt.Equal(start) {
		t.Fatalf("start-day exact search failed or admitted spoof: hits=%+v err=%v", page.Hits, err)
	}
	q.CapturedStart, q.CapturedEnd = day.Add(24*time.Hour), day.Add(48*time.Hour)
	page, err = s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].SourceID != receipt.SourceID || !page.Hits[0].CapturedAt.Equal(start.Add(time.Second)) {
		t.Fatalf("finalization-day exact search failed: hits=%+v err=%v", page.Hits, err)
	}
	q.Terms, q.MeetingIntervalOnly = nil, true
	page, err = s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 0 {
		t.Fatalf("start-only browse duplicated a finalization-day record: %+v %v", page.Hits, err)
	}
	q.CapturedStart, q.CapturedEnd = day, day.Add(24*time.Hour)
	page, err = s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].SourceID != receipt.SourceID || !page.Hits[0].CapturedAt.Equal(start) {
		t.Fatalf("start-only browse missed the crossing record: %+v %v", page.Hits, err)
	}
	q.Terms, q.MeetingIntervalOnly = []string{"cobalt"}, false
	q.CapturedStart, q.CapturedEnd = day.Add(-24*time.Hour), day
	page, err = s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 0 {
		t.Fatalf("out-of-scope hit: %+v %v", page.Hits, err)
	}
	q.MeetingInterval = false
	q.CapturedStart, q.CapturedEnd = day, day.Add(24*time.Hour)
	page, err = s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].SourceID != spoof.ContentID() {
		t.Fatalf("ordinary Search semantics changed: %+v %v", page.Hits, err)
	}
	q.MeetingInterval = true
	q.AppID = "editor.app"
	if _, err := s.SearchExact(ctx, q); !errors.Is(err, search.ErrInvalidRequest) {
		t.Fatalf("unscoped meeting flag accepted: %v", err)
	}
	q.AppID = meetingAppID
	if err := s.DeleteMeeting(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	page, err = s.SearchExact(ctx, q)
	if err != nil || len(page.Hits) != 0 {
		t.Fatalf("erased meeting survived interval search: %+v %v", page.Hits, err)
	}
}

func TestMeetingSourceReadBudgetDoesNotMasqueradeAsCorruption(t *testing.T) {
	s, _, _ := meetingStore(t)
	ctx := context.Background()
	m := fixtureMeeting("meeting-budget")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	r := fixtureMeetingFinal(m.ID, "segment", "A synthetic searchable recording.")
	receipt, err := s.Append(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	var completeBytes int
	if err := s.view(ctx, func(reader bolt.Reader) error {
		page := search.ExactPage{}
		_, _, found, err := s.meetingRecordForSourceReader(captureQueryReader{reader, &page, search.MaxIndexBytes}, receipt.SourceID)
		if err != nil || !found {
			t.Fatalf("unlimited read failed: found=%t err=%v", found, err)
		}
		completeBytes = page.Bytes
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, budget := range []int{1, completeBytes / 2, completeBytes - 1} {
		if err := s.view(ctx, func(reader bolt.Reader) error {
			page := search.ExactPage{}
			_, _, _, readErr := s.meetingRecordForSourceReader(captureQueryReader{reader, &page, budget}, receipt.SourceID)
			if !errors.Is(readErr, ErrTransactionBudget) || errors.Is(readErr, ErrCorrupt) || page.Bytes > budget {
				t.Fatalf("budget %d/%d misclassified: bytes=%d err=%v", budget, completeBytes, page.Bytes, readErr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
