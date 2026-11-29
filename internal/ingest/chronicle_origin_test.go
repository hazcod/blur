package ingest

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/storage/durable"
)

type unavailableOriginSink struct{ *durable.Store }

func (s unavailableOriginSink) TryChronicleAcquisition(at time.Time) (chronicle.AcquisitionReceipt, bool) {
	receipt, _ := s.Store.TryChronicleAcquisition(at)
	return receipt, false
}

func TestBoundedCaptureDoesNotUseUnavailableReceipt(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "A source captured while the cache is unavailable", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), unavailableOriginSink{store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("cold-cache source lost: %v %v", found, err)
	}
	if _, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
		t.Fatalf("unavailable receipt was used: %v %v", found, err)
	}
}

func TestBoundedCaptureBindsActualVisitToPreReadAuthority(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Visible page with enough evidence for a capture", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	before := time.Now().UTC()
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	visit, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), before)
	if err != nil || !found || visit.Before(before) || visit.After(time.Now().UTC()) {
		t.Fatalf("actual capture lacks pre-read origin: %v %v %v", visit, found, err)
	}
}

func TestBoundedCaptureDeletionDuringReadCannotRetagOldEvidence(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "A page read during a recap deletion", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	start := time.Now().UTC()
	calls := 0
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) {
		calls++
		if calls == 1 {
			if err := store.DeleteChronicle(ctx, "hour:"+start.Format("20060102T15Z")); err != nil {
				return capture.SanitizedObservation{}, err
			}
		}
		return o, nil
	}), store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("capture was lost: %v %v", found, err)
	}
	if _, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), start); err != nil || found {
		t.Fatalf("old read acquired fresh authority: %v %v", found, err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), start); err != nil || !found {
		t.Fatalf("later real visit not tagged: %v %v", found, err)
	}
}

func TestChronicleNotificationUsesCommittedPreReadReceiptForEachVisit(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "A page revisited after deleting its recap", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), store, nil)
	if err != nil {
		t.Fatal(err)
	}
	var receipts []*chronicle.AcquisitionReceipt
	service.SetChronicleObservationNotify(func(_ capture.SanitizedObservation, _ time.Time, receipt *chronicle.AcquisitionReceipt) {
		receipts = append(receipts, receipt)
	})
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 1 || receipts[0] == nil {
		t.Fatalf("first visit missing receipt: %+v", receipts)
	}
	if err := store.DeleteChronicle(ctx, receipts[0].Generation.HourID); err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 2 || receipts[1] == nil || receipts[1].Generation == receipts[0].Generation {
		t.Fatalf("first post-deletion visit missing refreshed receipt: %+v", receipts)
	}
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 3 || receipts[2] == nil || receipts[2].Generation == receipts[0].Generation {
		t.Fatalf("later revisit missing new receipt: %+v", receipts)
	}
}

func TestChronicleNotificationDoesNotAuthorizeUnavailableOrigin(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "A saved page with no origin authority", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) { return o, nil }), unavailableOriginSink{store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	service.SetChronicleObservationNotify(func(_ capture.SanitizedObservation, _ time.Time, receipt *chronicle.AcquisitionReceipt) {
		called = true
		if receipt != nil {
			t.Error("unavailable receipt authorized")
		}
	})
	if err := service.captureCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("missing limited-coverage notification")
	}
	if _, found, err := store.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("source not saved: %v %v", found, err)
	}
}

type clockedOriginFixture struct {
	*durable.Store
	called bool
}

func (s *clockedOriginFixture) TryChronicleAcquisition(time.Time) (chronicle.AcquisitionReceipt, bool) {
	panic("timestamped lookup used instead of snapshot-clock acquisition")
}
func (*clockedOriginFixture) UseChronicleSnapshotClock() {}

func (s *clockedOriginFixture) TryChronicleAcquisitionNow() (time.Time, chronicle.AcquisitionReceipt, bool) {
	s.called = true
	return s.Store.TryChronicleAcquisitionNow()
}
func TestBoundedCaptureUsesSnapshotClockBeforeReading(t *testing.T) {
	store := openTestStore(t)
	sink := &clockedOriginFixture{Store: store}
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "A page acquired with the snapshot clock", 512)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "opaque", AppID: o.AppID()}, events: make(chan platform.CaptureEvent)}
	service, err := newService(source, captureFunc(func(context.Context) (capture.SanitizedObservation, error) {
		if !sink.called {
			t.Fatal("receipt requested after reading")
		}
		return o, nil
	}), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.captureCurrent(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.ChronicleObservationOrigin(context.Background(), o.ContentID(), time.Now().UTC()); err != nil || !found {
		t.Fatalf("snapshot-clock visit not saved: %v %v", found, err)
	}
}
