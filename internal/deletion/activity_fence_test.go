package deletion

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type pausedSourceDeleteStore struct {
	*durable.Store
	entered, resume chan struct{}
}

func (s *pausedSourceDeleteStore) DeleteObservationRecord(ctx context.Context, id string) error {
	close(s.entered)
	select {
	case <-s.resume:
		return s.Store.DeleteObservationRecord(ctx, id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestSingleSourceDeletionFencesActivityThroughLiveScrub(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "blur.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	o, err := capture.SanitizeObservation("reader.app", "", "Synthetic source for activity deletion", 512)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservation(ctx, o); err != nil {
		t.Fatal(err)
	}
	wrapped := &pausedSourceDeleteStore{Store: store, entered: make(chan struct{}), resume: make(chan struct{})}
	engine := activity.New(activity.Config{})
	service, err := NewService(wrapped, engine)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := service.DeleteSource(WithoutTombstone(ctx), o.ContentID()); done <- err }()
	<-wrapped.entered
	fence, acquired := store.TrySourceAcquisitionFence()
	if acquired {
		_, err = store.TryApplyAcquiredActivity(capture.WithSourceAcquisitionFence(ctx, fence), engine, activity.Event{Kind: activity.Seen, Monotonic: 1, Wall: time.Now(), AppID: o.AppID(), SourceID: o.ContentID()})
	}
	close(wrapped.resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if acquired && !errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
		t.Fatalf("capture applied after live scrub during deletion: %v", err)
	}
}
