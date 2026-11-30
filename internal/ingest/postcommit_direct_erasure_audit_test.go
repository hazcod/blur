package ingest

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/platform"
)

type directEraseAfterCommit struct{ *documentOriginFixtureSink }

func (*directEraseAfterCommit) UseSourceAcquisitionFence() {}
func (s *directEraseAfterCommit) PutObservationAtWithChronicleOrigin(ctx context.Context, o capture.SanitizedObservation, at time.Time, r chronicle.AcquisitionReceipt) (bool, error) {
	eligible, err := s.Store.PutObservationAtWithChronicleOrigin(ctx, o, at, r)
	if err != nil {
		return false, err
	}
	if err = s.Store.DeleteObservationRecord(context.Background(), o.ContentID()); err != nil {
		return false, err
	}
	return eligible, nil
}
func TestDirectErasureAfterCommitCannotNotifyDeletedSource(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, err := capture.SanitizeObservation("reader.app", "", "synthetic deleted source", 512)
	if err != nil {
		t.Fatal(err)
	}
	sink := &directEraseAfterCommit{&documentOriginFixtureSink{&documentFixtureSink{Store: store}}}
	s, err := newService(&eventSource{probe: platform.CaptureProbe{TargetID: "x", AppID: o.AppID()}}, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	s.SetAcquiredChronicleObservationNotify(func(ctx context.Context, _ capture.SanitizedObservation, _ time.Time, _ *chronicle.AcquisitionReceipt) {
		store.PublishAcquiredNotification(ctx, func() { notices++ })
	})
	if err = s.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if notices != 0 {
		t.Fatalf("deleted source notified %d times", notices)
	}
}

func TestCurrentAcquisitionNotifiesChronicle(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, err := capture.SanitizeObservation("reader.app", "", "synthetic live source", 512)
	if err != nil {
		t.Fatal(err)
	}
	sink := &fencedSourceTestSink{Store: store}
	s, err := newService(&eventSource{probe: platform.CaptureProbe{TargetID: "x", AppID: o.AppID()}}, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	s.SetAcquiredChronicleObservationNotify(func(ctx context.Context, _ capture.SanitizedObservation, _ time.Time, _ *chronicle.AcquisitionReceipt) {
		store.PublishAcquiredNotification(ctx, func() { notices++ })
	})
	if err := s.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("live capture notified %d times", notices)
	}
}
