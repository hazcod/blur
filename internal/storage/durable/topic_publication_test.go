package durable

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage"
)

func TestTopicPublicationAllowsIndependentAppendButFencesAuthorityChanges(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe7), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	chunk := enrichmentFixture(t, s, "work.example", "Atlas uses Go.", derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas uses Go."})
	if err := s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	entity, found, err := s.GetInferredKnowledge(ctx, id)
	if err != nil || !found || len(entity.Facts) != 1 {
		t.Fatalf("missing fixture: %+v %t %v", entity, found, err)
	}
	epoch, ok := s.BeginTopicPublicationRead()
	if !ok {
		t.Fatal("no initial topic read")
	}
	other, err := capture.SanitizeObservation("editor.app", "work.example", "An unrelated new source.", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, other, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !s.PublishTopicRead(epoch, func() {}) {
		t.Fatal("independent source append invalidated topic authority")
	}
	// The pending activity journal is not yet searchable activity evidence.
	// Recording it must not cancel an otherwise current topic answer.
	at := time.Now()
	segment := activity.Segment{ID: "pending-topic-activity", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second), AppID: "editor.app", SourceIDs: []string{other.ContentID()}}
	if err := s.StageActivitySegment(ctx, segment); err != nil {
		t.Fatal(err)
	}
	if !s.PublishTopicRead(epoch, func() {}) {
		t.Fatal("pending activity invalidated topic authority")
	}
	if err := s.PutActivitySegment(ctx, segment); err != nil {
		t.Fatal(err)
	}
	if s.PublishTopicRead(epoch, func() {}) {
		t.Fatal("published activity failed to invalidate the topic read")
	}
	epoch, ok = s.BeginTopicPublicationRead()
	if !ok {
		t.Fatal("no fresh topic read after activity")
	}
	next, accepted, err := s.AppendQuestionAtTopicRead(ctx, storage.QuestionRecord{Question: "Who owns Atlas?", AskedAt: time.Now(), PlanKind: "lookup"}, epoch)
	if err != nil || !accepted || next != epoch || !s.PublishTopicRead(next, func() {}) {
		t.Fatalf("history invalidated its own read: next=%d accepted=%t err=%v", next, accepted, err)
	}
	if err := s.CorrectInferredFact(ctx, id, entity.Facts[0].ID, "Atlas uses Rust."); err != nil {
		t.Fatal(err)
	}
	if s.PublishTopicRead(epoch, func() {}) {
		t.Fatal("correction did not invalidate topic authority")
	}
	if _, accepted, err := s.AppendQuestionAtTopicRead(ctx, storage.QuestionRecord{Question: "Who owns Atlas?", AskedAt: time.Now(), PlanKind: "lookup"}, epoch); err != nil || accepted {
		t.Fatalf("stale history accepted: accepted=%t err=%v", accepted, err)
	}

	epoch, ok = s.BeginTopicPublicationRead()
	if !ok {
		t.Fatal("no fresh topic read")
	}
	if err := s.DeleteObservationRecord(ctx, chunk.SourceID); err != nil {
		t.Fatal(err)
	}
	if s.PublishTopicRead(epoch, func() {}) {
		t.Fatal("source deletion did not invalidate topic authority")
	}
}
