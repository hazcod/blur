package client

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestNativeChronicleNotificationDoesNotEnqueueErasedSource(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	o, err := capture.SanitizeObservation("reader.app", "", "synthetic observation", 512)
	if err != nil {
		t.Fatal(err)
	}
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
	if err := store.PutObservationAt(old, o, now); err != nil {
		t.Fatal(err)
	}
	f := &chronicleFeed{worker: &chronicle.Worker{}, queue: make(chan capturedEvidence, 1)}
	app := &LocalApp{store: store, chronicleFeed: f}
	if err := store.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	app.publishAcquiredChronicleEvidence(old, o, now, &origin)
	if len(f.queue) != 0 {
		t.Fatal("queued erased source")
	}
	fence, ok = store.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no fresh source fence")
	}
	fresh := capture.WithSourceAcquisitionFence(ctx, fence)
	if err := store.PutObservationAt(fresh, o, now); err != nil {
		t.Fatal(err)
	}
	origin, ok = store.TryChronicleAcquisition(now)
	if !ok {
		t.Fatal("no fresh recap receipt")
	}
	app.publishAcquiredChronicleEvidence(fresh, o, now, &origin)
	if len(f.queue) != 1 {
		t.Fatalf("queued %d live sources", len(f.queue))
	}
}
