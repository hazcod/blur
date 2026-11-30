package durable

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
)

func TestSourceErasureSubscribersReceiveDirectStagedAndBulk(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	a, stopA := s.SubscribeSourceErasure()
	defer stopA()
	b, stopB := s.SubscribeSourceErasure()
	defer stopB()
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case _, ok := <-ch:
			if !ok {
				t.Fatal("subscription closed early")
			}
		case <-time.After(time.Second):
			t.Fatal("missing erasure notification")
		}
	}
	noSignal := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
			t.Fatal("unexpected notification")
		default:
		}
	}
	o, _ := capture.SanitizeObservation("reader.app", "", "Synthetic first erasure source", 512)
	if err := s.PutObservation(ctx, o); err != nil {
		t.Fatal(err)
	}
	noSignal(a)
	noSignal(b)
	if err := s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	await(a)
	await(b)
	// Rolled-back transactions must not emit.
	err := s.Update(ctx, func(tx *Tx) error { tx.markSourceErasure(); return errors.New("rollback") })
	if err == nil {
		t.Fatal("rollback succeeded")
	}
	noSignal(a)
	noSignal(b)
	o, _ = capture.SanitizeObservation("reader.app", "", "Synthetic staged erasure source", 512)
	if err := s.PutObservation(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteSourceStaged(ctx, o.ContentID(), nil); err != nil {
		t.Fatal(err)
	}
	await(a)
	await(b)
	// Each subscriber receives its own bulk-intent wakeup; duplicate erasures
	// coalesce when the consumer has not yet drained its buffered channel.
	release, err := s.BeginSourceAcquisitionErasure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release, err = s.BeginSourceAcquisitionErasure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	await(a)
	await(b)
	noSignal(a)
	noSignal(b)
	stopA()
	if _, ok := <-a; ok {
		t.Fatal("cancel did not close subscription")
	}
	release, err = s.BeginSourceAcquisitionErasure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	await(b)
	s.state.sourceErasureSubscribersMu.Lock()
	n := len(s.state.sourceErasureSubscribers)
	s.state.sourceErasureSubscribersMu.Unlock()
	if n != 1 {
		t.Fatalf("subscriptions after cancel=%d", n)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-b; ok {
		t.Fatal("store close did not close subscription")
	}
	s.state.sourceErasureSubscribersMu.Lock()
	n = len(s.state.sourceErasureSubscribers)
	s.state.sourceErasureSubscribersMu.Unlock()
	if n != 0 {
		t.Fatalf("subscriptions retained after close=%d", n)
	}
	if ch, cancel := s.SubscribeSourceErasure(); ch != nil {
		cancel()
		t.Fatal("closed store accepted subscription")
	}
}

func TestSourceErasureSubscribersConcurrentClose(t *testing.T) {
	s := openReplicaTestStore(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 50; j++ {
				_, cancel := s.SubscribeSourceErasure()
				cancel()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for j := 0; j < 50; j++ {
			release, err := s.BeginSourceAcquisitionErasure(context.Background())
			if err == nil {
				release()
			}
		}
	}()
	close(start)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	s.state.sourceErasureSubscribersMu.Lock()
	n := len(s.state.sourceErasureSubscribers)
	s.state.sourceErasureSubscribersMu.Unlock()
	if n != 0 {
		t.Fatalf("subscriptions retained after concurrent close: %d", n)
	}
}
