package ingest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/platform"
)

type documentOriginFixtureSink struct{ *documentFixtureSink }

func (s *documentOriginFixtureSink) PublishDocumentCaptureWithChronicleOrigin(ctx context.Context, summary capture.CaptureSummary, origin chronicle.AcquisitionReceipt) (DocumentPublication, error) {
	result, err := s.Store.PublishCaptureWithChronicleOrigin(ctx, summary, origin)
	return DocumentPublication{Committed: result.Committed, New: result.New, SourceID: result.SourceID, OriginEligible: result.OriginEligible}, err
}

func TestDocumentOriginUsesPreOpenReceiptAcrossRoundsAndRevisit(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "fixture", AppID: "org.example.editor"}, events: make(chan platform.CaptureEvent)}
	capturer := &documentFixtureCapturer{raw: strings.Repeat("Synthetic large document text ", 4000)}
	sink := &documentOriginFixtureSink{&documentFixtureSink{Store: store}}
	service, err := newService(source, capturer, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	var origins []*chronicle.AcquisitionReceipt
	service.SetChronicleDocumentNotify(func(_ capture.CaptureSummary, _ bool, _ string, origin *chronicle.AcquisitionReceipt) {
		origins = append(origins, origin)
	})
	handled, state, _, err := service.captureDocumentCurrent(ctx)
	if err != nil || !handled || state != HealthReading {
		t.Fatalf("first round: %v %v %v", handled, state, err)
	}
	at := service.document.Header().CapturedAt()
	if err := store.DeleteChronicle(ctx, "hour:"+at.UTC().Format("20060102T15Z")); err != nil {
		t.Fatal(err)
	}
	for service.document != nil {
		if _, _, _, err := service.captureDocumentCurrent(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(origins) != 1 || origins[0] != nil {
		t.Fatalf("old document got origin: %+v", origins)
	}
	for len(origins) < 2 {
		if _, _, _, err := service.captureDocumentCurrent(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if origins[1] == nil || origins[1].Generation.HourID != "hour:"+at.UTC().Format("20060102T15Z") {
		t.Fatalf("fresh revisit lost origin: %+v", origins)
	}
}

type unavailableDocumentOriginFixtureSink struct{ *documentOriginFixtureSink }

func (s *unavailableDocumentOriginFixtureSink) TryChronicleAcquisition(at time.Time) (chronicle.AcquisitionReceipt, bool) {
	r, _ := s.Store.TryChronicleAcquisition(at)
	return r, false
}
func TestDocumentOriginUnavailableReceiptCannotAuthorizeSavedVisit(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	source := &eventSource{probe: platform.CaptureProbe{TargetID: "fixture", AppID: "org.example.editor"}, events: make(chan platform.CaptureEvent)}
	capturer := &documentFixtureCapturer{raw: "A synthetic saved document with unavailable authority"}
	sink := &unavailableDocumentOriginFixtureSink{&documentOriginFixtureSink{&documentFixtureSink{Store: store}}}
	service, err := newService(source, capturer, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	service.SetChronicleDocumentNotify(func(summary capture.CaptureSummary, _ bool, _ string, origin *chronicle.AcquisitionReceipt) {
		called = true
		if origin != nil {
			t.Error("unavailable authority was used")
		}
		if _, found, err := store.GetCapture(ctx, summary.ContentID()); err != nil || !found {
			t.Errorf("saved document missing: %v %v", found, err)
		}
	})
	if _, _, _, err := service.captureDocumentCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("publication callback not delivered")
	}
}
