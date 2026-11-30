package ingest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/storage"
)

func TestRunRecoversSightingAfterDirectErasure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := openTestStore(t)
	o, err := capture.SanitizeObservation("reader.app", "", "synthetic source that remains visible", 512)
	if err != nil {
		t.Fatal(err)
	}
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "x", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	svc, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), &fencedSourceTestSink{store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cycle := make(chan struct{}, 3)
	svc.onCaptureCycle = func() { cycle <- struct{}{} }
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	awaitCycle := func() {
		t.Helper()
		select {
		case <-cycle:
		case e := <-done:
			t.Fatalf("capture service stopped: %v", e)
		case <-time.After(5 * time.Second):
			t.Fatal("capture timed out")
		}
	}
	awaitCycle()
	if err := store.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	source.events <- platform.CaptureEvent{Kind: "focused_context_changed"}
	awaitCycle()
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || found {
		t.Fatalf("erasure prematurely restored: found=%v err=%v", found, err)
	}
	select {
	case err := <-done:
		t.Fatalf("capture service stopped after missing sighting: %v", err)
	default:
	}
	source.events <- platform.CaptureEvent{Kind: "focused_context_changed"}
	awaitCycle()
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("fresh acquisition not saved: found=%v err=%v", found, err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service did not stop")
	}
}

type invalidSightingSink struct{ *fencedSourceTestSink }

func (s *invalidSightingSink) RecordObservationSightingWithChronicleOrigin(context.Context, capture.SanitizedObservation, time.Time, chronicle.AcquisitionReceipt) (bool, error) {
	return false, &storage.StoreError{Code: storage.Invalid}
}
func TestRunStillStopsOnOtherSightingErrors(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, err := capture.SanitizeObservation("reader.app", "", "synthetic valid observation text", 512)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := newService(&eventSource{probe: platform.CaptureProbe{TargetID: "x", AppID: o.AppID()}}, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), &invalidSightingSink{&fencedSourceTestSink{store}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if err = svc.captureCurrent(ctx); !errors.Is(err, ErrStoreWrite) {
		t.Fatalf("invalid sighting unexpectedly accepted: %v", err)
	}
}
