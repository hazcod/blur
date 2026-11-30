package ingest

import (
	"context"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/platform"
)

type documentDeleteAfterCommit struct {
	*documentOriginFixtureSink
	erase bool
}

func (*documentDeleteAfterCommit) UseSourceAcquisitionFence() {}
func (s *documentDeleteAfterCommit) PublishDocumentCaptureWithChronicleOrigin(ctx context.Context, summary capture.CaptureSummary, origin chronicle.AcquisitionReceipt) (DocumentPublication, error) {
	receipt, err := s.documentOriginFixtureSink.PublishDocumentCaptureWithChronicleOrigin(ctx, summary, origin)
	if err == nil && receipt.Committed && s.erase {
		err = s.Store.DeleteObservationRecord(context.Background(), summary.ContentID())
	}
	return receipt, err
}
func TestDocumentNotificationUsesOriginalSourceFenceAcrossRounds(t *testing.T) {
	for _, erase := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "erased"}[erase], func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			sink := &documentDeleteAfterCommit{documentOriginFixtureSink: &documentOriginFixtureSink{&documentFixtureSink{Store: store}}, erase: erase}
			source := &eventSource{probe: platform.CaptureProbe{TargetID: "fixture", AppID: "org.example.editor"}}
			capturer := &documentFixtureCapturer{raw: strings.Repeat("synthetic multipart document text ", 4000)}
			s, err := newService(source, capturer, sink, nil)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			s.SetAcquiredChronicleDocumentNotify(func(ctx context.Context, _ capture.CaptureSummary, _ bool, _ string, _ *chronicle.AcquisitionReceipt) {
				store.PublishAcquiredNotification(ctx, func() { calls++ })
			})
			for i := 0; i < 20; i++ {
				if _, _, _, err = s.captureDocumentCurrent(ctx); err != nil {
					t.Fatal(err)
				}
				if s.document == nil {
					break
				}
			}
			if s.document != nil {
				t.Fatal("document did not finish")
			}
			want := 1
			if erase {
				want = 0
			}
			if calls != want {
				t.Fatalf("notifications = %d, want %d", calls, want)
			}
		})
	}
}
