package client

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestNativeDocumentNotificationDoesNotEnqueueStaleSource(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	now := time.Now().UTC()
	origin, ok := store.TryChronicleAcquisition(now)
	if !ok {
		t.Fatal("no recap receipt")
	}
	fence, ok := store.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no source fence")
	}
	old := capture.WithSourceAcquisitionFence(ctx, fence)
	builder, err := capture.NewCaptureBuilder("reader.app", "", strings.Repeat("a", 64), now)
	if err != nil {
		t.Fatal(err)
	}
	sink := func(context.Context, []capture.CapturePart) error { return nil }
	if err = builder.Write(ctx, "Synthetic document fixture", sink); err != nil {
		t.Fatal(err)
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "", "synthetic source", 512)
	if err = store.PutObservationAt(old, o, now); err != nil {
		t.Fatal(err)
	}
	f := &chronicleFeed{worker: &chronicle.Worker{}, ctx: ctx, captureWake: make(chan struct{}, 1)}
	app := &LocalApp{store: store, chronicleFeed: f}
	if err = store.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	app.publishAcquiredChronicleDocument(old, summary, true, strings.Repeat("b", 64), &origin)
	if len(f.captures) != 0 {
		t.Fatal("queued stale document")
	}
	fence, ok = store.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no fresh source fence")
	}
	fresh := capture.WithSourceAcquisitionFence(ctx, fence)
	origin, ok = store.TryChronicleAcquisition(now)
	if !ok {
		t.Fatal("no fresh recap receipt")
	}
	app.publishAcquiredChronicleDocument(fresh, summary, true, strings.Repeat("b", 64), &origin)
	if len(f.captures) != 1 {
		t.Fatalf("queued %d live documents", len(f.captures))
	}
}
