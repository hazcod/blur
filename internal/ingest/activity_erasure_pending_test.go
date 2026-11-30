package ingest

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/platform"
)

func TestUnstagedActivityCannotReturnAfterDeletionAndRecapture(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	source, err := capture.SanitizeObservation("reader.app", "", "Synthetic source with an unstaged interval", 512)
	if err != nil {
		t.Fatal(err)
	}
	sink := &fencedSourceTestSink{Store: store}
	epoch := time.Now().Add(-time.Hour)
	engine := activity.New(activity.Config{})
	service, err := newServiceWithActivity(&eventSource{probe: platform.CaptureProbe{TargetID: "synthetic", AppID: source.AppID()}}, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return source, nil }), sink, engine, sink, epoch, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	segments, err := engine.Apply(activity.Event{Kind: activity.Seen, Monotonic: now.Sub(epoch).Nanoseconds(), Wall: now.UTC(), AppID: source.AppID(), SourceID: source.ContentID()})
	if err != nil || len(segments) != 1 {
		t.Fatalf("could not prepare an in-memory interval: %v, %v", segments, err)
	}
	service.enqueueActivity(segments)
	if err := store.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, source, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := service.flushPendingActivity(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := store.GetActivitySegments(ctx, []string{segments[0].ID})
	if err != nil || len(stored) != 0 {
		t.Fatalf("deleted in-memory interval returned after recapture: %v, %v", stored, err)
	}
}

type deleteAfterActivityCommitSink struct{ *fencedSourceTestSink }

func (s *deleteAfterActivityCommitSink) PutObservationAtWithChronicleOrigin(ctx context.Context, o capture.SanitizedObservation, at time.Time, r chronicle.AcquisitionReceipt) (bool, error) {
	eligible, err := s.Store.PutObservationAtWithChronicleOrigin(ctx, o, at, r)
	if err != nil {
		return false, err
	}
	return eligible, s.Store.DeleteObservationRecord(context.Background(), o.ContentID())
}

func TestDeletedCaptureCannotInstallActivityAfterCommit(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	source, err := capture.SanitizeObservation("reader.app", "", "Synthetic source deleted after capture commit", 512)
	if err != nil {
		t.Fatal(err)
	}
	sink := &deleteAfterActivityCommitSink{&fencedSourceTestSink{Store: store}}
	epoch := time.Now().Add(-time.Hour)
	engine := activity.New(activity.Config{})
	service, err := newServiceWithActivity(&eventSource{probe: platform.CaptureProbe{TargetID: "synthetic", AppID: source.AppID()}}, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return source, nil }), sink, engine, sink, epoch, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	segments, err := engine.Apply(activity.Event{Kind: activity.Idle, Monotonic: now.Sub(epoch).Nanoseconds(), Wall: now.UTC()})
	if err != nil || len(segments) != 0 {
		t.Fatalf("deleted capture installed active activity: %v, %v", segments, err)
	}
}
