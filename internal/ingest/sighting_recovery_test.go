package ingest

import (
	"context"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/platform"
	"testing"
)

func TestDuplicateCaptureCanRecoverAfterDirectDeletion(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, err := capture.SanitizeObservation("reader.app", "", "synthetic source that remains visible", 512)
	if err != nil {
		t.Fatal(err)
	}
	sink := &documentOriginFixtureSink{&documentFixtureSink{Store: store}}
	s, err := newService(&eventSource{probe: platform.CaptureProbe{TargetID: "x", AppID: o.AppID()}}, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if err = store.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	_ = s.captureCurrent(ctx)
	if err = s.captureCurrent(ctx); err != nil {
		t.Fatalf("later fresh capture did not recover: %v", err)
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("fresh capture missing found=%v err=%v", found, err)
	}
}
