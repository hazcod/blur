package durable

import (
	"context"
	"github.com/hazcod/blur/internal/capture"
	"testing"
	"time"
)

func TestAcquiredNotificationFencedAgainstDeletion(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "", "notification fixture", 512)
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no fence")
	}
	old := capture.WithSourceAcquisitionFence(ctx, fence)
	if err := s.PutObservationAt(old, o, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	called := false
	if s.PublishAcquiredNotification(old, func() { called = true }) || called {
		t.Fatal("deleted acquisition notified")
	}
}
func TestAcquiredNotificationOrdersWithDelete(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "", "notification fixture", 512)
	fence, ok := s.TrySourceAcquisitionFence()
	if !ok {
		t.Fatal("no fence")
	}
	acquired := capture.WithSourceAcquisitionFence(ctx, fence)
	if err := s.PutObservationAt(acquired, o, time.Now()); err != nil {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
	go func() { done <- s.PublishAcquiredNotification(acquired, func() { close(entered); <-release }) }()
	<-entered
	deleted := make(chan error, 1)
	go func() { deleted <- s.DeleteObservationRecord(ctx, o.ContentID()) }()
	select {
	case err := <-deleted:
		t.Fatalf("delete passed fenced notification: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if !<-done {
		t.Fatal("notification not accepted")
	}
	select {
	case err := <-deleted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("delete blocked after notification completed")
	}
}
