package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/durable"
)

type fencedSourceTestSink struct{ *durable.Store }

func (*fencedSourceTestSink) UseSourceAcquisitionFence() {}

func TestSourceErasureDuringNativeCaptureDoesNotRestoreDeletedSource(t *testing.T) {
	for _, throughService := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "deletion-service"}[throughService], func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			observation, _ := capture.SanitizeObservation("reader.app", "example.test", "Private synthetic source erased during capture", 512)
			if err := store.PutObservation(ctx, observation); err != nil {
				t.Fatal(err)
			}
			deleter, err := deletion.NewService(store, nil)
			if err != nil {
				t.Fatal(err)
			}
			source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: observation.AppID()}, events: make(chan platform.CaptureEvent)}
			calls, notifications := 0, 0
			service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) {
				calls++
				if calls == 1 {
					if throughService {
						_, err = deleter.DeleteSource(ctx, observation.ContentID())
					} else {
						err = store.DeleteObservationRecord(ctx, observation.ContentID())
					}
					if err != nil {
						return capture.SanitizedObservation{}, err
					}
				}
				return observation, nil
			}), &fencedSourceTestSink{store}, nil)
			if err != nil {
				t.Fatal(err)
			}
			service.SetChronicleObservationNotify(func(capture.SanitizedObservation, time.Time, *chronicle.AcquisitionReceipt) { notifications++ })
			if err := service.captureCurrent(ctx); err != nil {
				t.Fatal(err)
			}
			if _, found, err := store.GetObservation(ctx, observation.ContentID()); err != nil || found {
				t.Fatalf("source resurrected after erasure: found=%v err=%v", found, err)
			}
			if notifications != 0 {
				t.Fatalf("erased capture notified %d times", notifications)
			}
			if err := service.captureCurrent(ctx); err != nil {
				t.Fatal(err)
			}
			if _, found, err := store.GetObservation(ctx, observation.ContentID()); err != nil || !found {
				t.Fatalf("fresh revisit lost: found=%v err=%v", found, err)
			}
			if notifications != 1 {
				t.Fatalf("fresh revisit notifications=%d", notifications)
			}
		})
	}
}

func TestSourceErasureInvalidatesDuplicateAndAllowsFreshRevisit(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic previous captured visit", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	calls := 0
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) {
		calls++
		if calls == 2 {
			if err := store.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
				return capture.SanitizedObservation{}, err
			}
		}
		return o, nil
	}), &fencedSourceTestSink{store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || found {
		t.Fatalf("deleted source remains: %v %v", found, err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("fresh revisit not saved: %v %v", found, err)
	}
}

func TestBulkErasureFencesCaptureMissingFromInitialCatalog(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "all"}[all], func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			deleter, err := deletion.NewService(store, nil)
			if err != nil {
				t.Fatal(err)
			}
			o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic in-flight source absent from catalog", 512)
			source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
			service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) {
				if all {
					_, err = deleter.DeleteAll(ctx)
				} else {
					_, err = deleter.DeleteBefore(ctx, time.Now().UTC().Add(time.Hour))
				}
				if err != nil {
					return capture.SanitizedObservation{}, err
				}
				return o, nil
			}), &fencedSourceTestSink{store}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := service.captureCurrent(ctx); err != nil {
				t.Fatal(err)
			}
			if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || found {
				t.Fatalf("in-flight source survived bulk erasure: %v %v", found, err)
			}
		})
	}
}

type pausedSourceCatalog struct {
	*durable.Store
	scanned chan struct{}
	release chan struct{}
}

func (s *pausedSourceCatalog) ListObservationPage(ctx context.Context, req storage.ObservationPageRequest) (storage.ObservationPage, error) {
	page, err := s.Store.ListObservationPage(ctx, req)
	close(s.scanned)
	select {
	case <-s.release:
	case <-ctx.Done():
		return storage.ObservationPage{}, ctx.Err()
	}
	return page, err
}
func TestBulkErasureFencesCaptureBeforeCatalogScan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := openTestStore(t)
	catalog := &pausedSourceCatalog{Store: store, scanned: make(chan struct{}), release: make(chan struct{})}
	deleter, err := deletion.NewService(catalog, nil)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic source racing a bulk scan", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	started, finishRead := make(chan struct{}), make(chan struct{})
	service, err := newService(source, captureFunc(func(ctx context.Context) (capture.SanitizedObservation, error) {
		close(started)
		select {
		case <-finishRead:
			return o, nil
		case <-ctx.Done():
			return capture.SanitizedObservation{}, ctx.Err()
		}
	}), &fencedSourceTestSink{store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	captured := make(chan error, 1)
	go func() { captured <- service.captureCurrent(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("capture did not start:", ctx.Err())
	}
	deleted := make(chan error, 1)
	go func() { _, err := deleter.DeleteBefore(ctx, time.Now().UTC().Add(time.Hour)); deleted <- err }()
	select {
	case <-catalog.scanned:
	case <-ctx.Done():
		t.Fatal("catalog scan did not start:", ctx.Err())
	}
	close(finishRead)
	if err := <-captured; err != nil {
		t.Fatal(err)
	}
	close(catalog.release)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || found {
		t.Fatalf("bulk scan missed in-flight capture: %v %v", found, err)
	}
}

type fencedDocumentSourceFixture struct{ *documentOriginFixtureSink }

func (*fencedDocumentSourceFixture) UseSourceAcquisitionFence() {}

func TestSourceErasureDiscardsUnfinishedDocumentStage(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	old, _ := capture.SanitizeObservation("reader.app", "example.test", "Synthetic source to delete", 512)
	if err := store.PutObservation(ctx, old); err != nil {
		t.Fatal(err)
	}
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "fixture", AppID: "org.example.editor"}, events: make(chan platform.CaptureEvent)}
	capturer := &documentFixtureCapturer{raw: strings.Repeat("Synthetic large document text ", 4000)}
	sink := &fencedDocumentSourceFixture{&documentOriginFixtureSink{&documentFixtureSink{Store: store}}}
	service, err := newService(source, capturer, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	notifications := 0
	service.SetDocumentNotify(func(capture.CaptureSummary, bool) { notifications++ })
	handled, state, _, err := service.captureDocumentCurrent(ctx)
	if err != nil || !handled || state != HealthReading {
		t.Fatalf("initial read: %v %v %v", handled, state, err)
	}
	header := service.document.Header()
	if err := store.DeleteObservationRecord(ctx, old.ContentID()); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err = service.captureDocumentCurrent(ctx)
	if err != nil || !handled {
		t.Fatalf("stale stage was not discarded normally: %v %v", handled, err)
	}
	if service.document != nil || !capturer.opened[0].closed || notifications != 0 {
		t.Fatalf("stale document remained active: doc=%v notified=%d", service.document != nil, notifications)
	}
	if err := store.AppendCaptureParts(ctx, header, nil); !errors.Is(err, durable.ErrCaptureConflict) {
		t.Fatalf("stale stage was not cleaned: %v", err)
	}
}

func TestReviewBulkCaptureStartsAfterScan(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "all"}[all], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			store := openTestStore(t)
			catalog := &pausedSourceCatalog{Store: store, scanned: make(chan struct{}), release: make(chan struct{})}
			deleter, err := deletion.NewService(catalog, nil)
			if err != nil {
				t.Fatal(err)
			}
			deleted := make(chan error, 1)
			go func() {
				var err error
				if all {
					_, err = deleter.DeleteAll(ctx)
				} else {
					_, err = deleter.DeleteBefore(ctx, time.Now().UTC().Add(time.Hour))
				}
				deleted <- err
			}()
			select {
			case <-catalog.scanned:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			o, err := capture.SanitizeObservation("reader.app", "example.test", "Synthetic post scan source should match retention cutoff", 512)
			if err != nil {
				t.Fatal(err)
			}
			src := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
			service, err := newService(src, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), &fencedSourceTestSink{store}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = service.captureCurrent(ctx); err != nil {
				t.Fatal(err)
			}
			close(catalog.release)
			if err = <-deleted; err != nil {
				t.Fatal(err)
			}
			if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || found {
				t.Fatalf("eligible source survives completed bulk erasure: found=%v err=%v", found, err)
			}
		})
	}
}

type failingSourceCatalog struct{ *durable.Store }

func (s *failingSourceCatalog) ListObservationPage(context.Context, storage.ObservationPageRequest) (storage.ObservationPage, error) {
	return storage.ObservationPage{}, errors.New("synthetic catalog failure")
}

func TestBulkErasureReleasesAcquisitionOnFailureOrCancellation(t *testing.T) {
	t.Run("failure", func(t *testing.T) {
		store := openTestStore(t)
		deleter, err := deletion.NewService(&failingSourceCatalog{store}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deleter.DeleteBefore(context.Background(), time.Now().UTC()); err == nil {
			t.Fatal("expected catalog failure")
		}
		if _, ok := store.TrySourceAcquisitionFence(); !ok {
			t.Fatal("failure left acquisition blocked")
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		store := openTestStore(t)
		catalog := &pausedSourceCatalog{Store: store, scanned: make(chan struct{}), release: make(chan struct{})}
		deleter, err := deletion.NewService(catalog, nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := deleter.DeleteBefore(ctx, time.Now().UTC()); done <- err }()
		select {
		case <-catalog.scanned:
		case <-time.After(10 * time.Second):
			t.Fatal("catalog was not scanned")
		}
		if _, ok := store.TrySourceAcquisitionFence(); ok {
			t.Fatal("acquisition admitted during scan")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled delete: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("cancellation did not stop scan")
		}
		if _, ok := store.TrySourceAcquisitionFence(); !ok {
			t.Fatal("cancellation left acquisition blocked")
		}
	})
}

type pausedKnowledgeClear struct {
	*durable.Store
	started chan struct{}
	release chan struct{}
}

func (s *pausedKnowledgeClear) DeleteAllKnowledge(ctx context.Context) error {
	close(s.started)
	select {
	case <-s.release:
		return s.Store.DeleteAllKnowledge(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestBulkErasureKeepsGateUntilFinalPhases(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := openTestStore(t)
	paused := &pausedKnowledgeClear{Store: store, started: make(chan struct{}), release: make(chan struct{})}
	deleter, err := deletion.NewService(paused, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := deleter.DeleteAll(ctx); done <- err }()
	select {
	case <-paused.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, ok := store.TrySourceAcquisitionFence(); ok {
		t.Fatal("capture admitted during final deletion phase")
	}
	close(paused.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, ok := store.TrySourceAcquisitionFence(); !ok {
		t.Fatal("capture remained blocked after deletion")
	}
}
