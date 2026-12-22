package client

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/preferences"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestNativeCaptureCommitRejectsPreErasureRead(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	prefs, err := preferences.NewStore(filepath.Join(testdir.Private(t), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	config := preferences.DefaultConfig()
	config.CaptureEnabled = true
	if err := prefs.Save(ctx, config); err != nil {
		t.Fatal(err)
	}
	sink := &nativeCaptureCommitSink{store: store, preferences: prefs}
	observation, err := capture.SanitizeObservation("reader.app", "example.test", "Synthetic native source deleted during read", 512)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservation(ctx, observation); err != nil {
		t.Fatal(err)
	}
	fence, ok := sink.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("native source fence unavailable")
	}
	if err := store.DeleteObservationRecord(ctx, observation.ContentID()); err != nil {
		t.Fatal(err)
	}
	oldCtx := capture.WithSourceAcquisitionFence(ctx, fence)
	if err := sink.PutObservationAt(oldCtx, observation, time.Now().UTC()); !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("old native read was not rejected: %v", err)
	}
	if _, found, err := store.GetObservation(ctx, observation.ContentID()); err != nil || found {
		t.Fatalf("deleted source was restored: found=%v err=%v", found, err)
	}
}
