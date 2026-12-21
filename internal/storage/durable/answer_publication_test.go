package durable

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage"
)

// An answer in flight is the truthful answer as of the moment it was asked. A
// new screen capture cannot edit anything that answer read, so it must not
// reject it; capture is continuous while people wait for an answer. Anything
// that can change what the answer says still does.
func TestAnswerPublicationAllowsNewCapturesButFencesEveryOtherChange(t *testing.T) {
	s, _, _ := meetingStore(t)
	fence, ok := any(s).(storage.AnswerReadPublicationFence)
	if !ok {
		t.Fatal("store has no answer publication contract")
	}
	history, ok := any(s).(storage.AnswerQuestionHistoryReadWriter)
	if !ok {
		t.Fatal("store has no answer history contract")
	}
	ctx := context.Background()
	m := fixtureMeeting("answer-scope")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	spoken, err := s.Append(ctx, fixtureMeetingFinal(m.ID, "one", "The saved launch owner is Mira."))
	if err != nil {
		t.Fatal(err)
	}
	cited, err := capture.SanitizeObservation("browser.app", "work.example", "The launch checklist the answer cites.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, cited, m.StartedAt); err != nil {
		t.Fatal(err)
	}
	begin := func() uint64 {
		t.Helper()
		epoch, stable := fence.BeginAnswerPublicationRead()
		if !stable {
			t.Fatal("answer read unavailable")
		}
		return epoch
	}

	answer := begin()
	global, stable := s.BeginPublicationRead()
	if !stable {
		t.Fatal("global read unavailable")
	}
	other, err := capture.SanitizeObservation("editor.app", "garden.example", "An unrelated gardening checklist seen while waiting.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, other, m.StartedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if s.PublishRead(global, func() {}) {
		t.Fatal("fixture no longer separates the answer scope from the global scope")
	}
	if !fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("a new capture rejected an answer in flight")
	}
	at := m.StartedAt.Add(2 * time.Minute)
	segment := activity.Segment{ID: "pending-answer-activity", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second), AppID: "editor.app", SourceIDs: []string{other.ContentID()}}
	if err := s.StageActivitySegment(ctx, segment); err != nil {
		t.Fatal(err)
	}
	if !fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("pending activity rejected an answer in flight")
	}
	next, accepted, err := history.AppendQuestionAtAnswerRead(ctx, storage.QuestionRecord{Question: "Who owns the launch?", AskedAt: time.Now(), PlanKind: "lookup"}, answer)
	if err != nil || !accepted || next != answer || !fence.PublishAnswerRead(next, func() {}) {
		t.Fatalf("history invalidated its own read: next=%d accepted=%t err=%v", next, accepted, err)
	}

	// Committed activity changes time totals and timelines.
	if err := s.PutActivitySegment(ctx, segment); err != nil {
		t.Fatal(err)
	}
	if fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("published activity did not reject the answer")
	}
	if _, accepted, err := history.AppendQuestionAtAnswerRead(ctx, storage.QuestionRecord{Question: "Who owns the launch?", AskedAt: time.Now(), PlanKind: "lookup"}, answer); err != nil || accepted {
		t.Fatalf("stale history accepted: accepted=%t err=%v", accepted, err)
	}

	// A change to the recording archive changes what a spoken answer says.
	answer = begin()
	if _, err := s.Append(ctx, fixtureMeetingFinal(m.ID, "two", "The new saved phrase adds a review checklist.")); err != nil {
		t.Fatal(err)
	}
	if fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("a recording change did not reject the answer")
	}

	// Erasing a screen source or spoken words must never be outlived.
	answer = begin()
	if err := s.DeleteObservationRecord(ctx, cited.ContentID()); err != nil {
		t.Fatal(err)
	}
	if fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("source erasure did not reject the answer")
	}
	answer = begin()
	if err := s.DeleteObservationRecord(ctx, spoken.SourceID); err != nil {
		t.Fatal(err)
	}
	if fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("erasing spoken words did not reject the answer")
	}

	answer = begin()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if fence.PublishAnswerRead(answer, func() {}) {
		t.Fatal("a closed store published an answer")
	}
}
