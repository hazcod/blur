package ingest

import (
	"context"
	"errors"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

type DocumentCapturer interface {
	OpenDocument(context.Context, time.Time) (capture.DocumentJob, error)
}
type DocumentPublication struct {
	Committed, New bool
	OriginEligible bool
	// SourceID is the canonical first-part identity, from the committed durable
	// receipt. On duplicate publication it must use the original publication.
	SourceID string
}
type DocumentSink interface {
	EncryptedAtRest() bool
	BeginCapture(context.Context, capture.CaptureHeader) error
	AppendCaptureParts(context.Context, capture.CaptureHeader, []capture.CapturePart) error
	PublishDocumentCapture(context.Context, capture.CaptureSummary) (DocumentPublication, error)
	DiscardCaptureStage(context.Context, string) error
}

type chronicleDocumentSink interface {
	PublishDocumentCaptureWithChronicleOrigin(context.Context, capture.CaptureSummary, chronicle.AcquisitionReceipt) (DocumentPublication, error)
}

// Configure before Run. The receipt is nil when the committed visit has no
// verified pre-read authority; this callback must not block capture.
func (s *Service) SetChronicleDocumentNotify(notify func(capture.CaptureSummary, bool, string, *chronicle.AcquisitionReceipt)) {
	if s == nil || s.started.Load() {
		return
	}
	s.onChronicleDocument = notify
}

// SetAcquiredChronicleDocumentNotify supplies the original acquisition
// context to a trusted native publisher. Configure before Run.
func (s *Service) SetAcquiredChronicleDocumentNotify(notify func(context.Context, capture.CaptureSummary, bool, string, *chronicle.AcquisitionReceipt)) {
	if s == nil || s.started.Load() {
		return
	}
	s.onAcquiredChronicleDocument = notify
}

func (s *Service) SetDocumentNotify(notify func(capture.CaptureSummary, bool)) {
	if s == nil || s.started.Load() {
		return
	}
	s.onDocument = notify
}

func (s *Service) closeDocument() {
	s.documentOrigin = chronicle.AcquisitionReceipt{}
	s.documentFence = capture.SourceAcquisitionFence{}
	s.documentFenced = false
	if s.document == nil {
		return
	}
	job := s.document
	s.document = nil
	id := job.Header().CaptureID()
	job.Close()
	if sink, ok := s.sink.(DocumentSink); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		// Failed cleanup remains encrypted and private; durable startup recovery
		// drains unpublished stages before permitting ordinary reads.
		if err := sink.DiscardCaptureStage(ctx, id); err != nil {
			s.logger.Warn("capture stage cleanup deferred", "operation", "capture", "result", "cleanup_pending")
		}
	}
}

func (s *Service) discardSupersededDocument() (bool, HealthState, bool, error) {
	s.closeDocument()
	s.lastContentID = ""
	s.skipped.Add(1)
	return true, HealthUnavailable, false, nil
}

// One round per event-loop turn. New focus, pause, policy changes and idle state
// are serviced between rounds instead of letting a large document monopolize
// the capture goroutine. No part is visible before the checked final summary.
func (s *Service) captureDocumentCurrent(ctx context.Context) (bool, HealthState, bool, error) {
	capturer, capable := s.capture.(DocumentCapturer)
	sink, writable := s.sink.(DocumentSink)
	if !capable || !writable {
		return false, "", false, nil
	}
	writeCtx := ctx
	if s.document == nil {
		var fence capture.SourceAcquisitionFence
		var fenced, available bool
		writeCtx, fence, fenced, available = sourceAcquisition(ctx, s.sink)
		if !available {
			s.lastContentID = ""
			s.skipped.Add(1)
			return true, HealthUnavailable, false, nil
		}
		at := time.Now().UTC()
		var origin chronicle.AcquisitionReceipt
		if _, canPublish := s.sink.(chronicleDocumentSink); canPublish {
			if originSink, ok := s.sink.(chronicleOriginSink); ok {
				acquiredAt, candidate, available := acquireChronicleOrigin(originSink)
				at = acquiredAt
				if available {
					origin = candidate
				}
			}
		}
		job, err := capturer.OpenDocument(ctx, at)
		if errors.Is(err, capture.ErrDocumentUnsupported) {
			return false, "", false, nil
		}
		if err != nil {
			return true, "", false, err
		}
		if job == nil || job.Header().ValidateForAdmission() != nil {
			if job != nil {
				job.Close()
			}
			return true, "", false, ErrCaptureFailed
		}
		s.document = job
		s.documentOrigin = origin
		s.documentFence, s.documentFenced = fence, fenced
		if err := sink.BeginCapture(writeCtx, job.Header()); err != nil {
			if errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
				return s.discardSupersededDocument()
			}
			s.closeDocument()
			return true, "", false, documentWriteError(err)
		}
	}
	if s.documentFenced {
		writeCtx = capture.WithSourceAcquisitionFence(ctx, s.documentFence)
	}
	job := s.document
	var writeErr error
	progress, err := job.Read(ctx, func(round context.Context, parts []capture.CapturePart) error {
		if s.documentFenced {
			round = capture.WithSourceAcquisitionFence(round, s.documentFence)
		}
		writeErr = sink.AppendCaptureParts(round, job.Header(), parts)
		return writeErr
	})
	if err != nil {
		if errors.Is(writeErr, capture.ErrSourceAcquisitionSuperseded) {
			return s.discardSupersededDocument()
		}
		s.closeDocument()
		if writeErr != nil {
			return true, "", false, documentWriteError(writeErr)
		}
		if capture.DocumentFallbackAllowed(err) {
			return false, "", false, nil
		}
		return true, "", false, err
	}
	if !progress.Done {
		return true, HealthReading, progress.StructureLimited, nil
	}
	summary := progress.Summary
	if summary.ValidateForAdmission() != nil || summary.Header().CaptureID() != job.Header().CaptureID() {
		s.closeDocument()
		return true, "", false, ErrCaptureFailed
	}
	var receipt DocumentPublication
	if originSink, ok := s.sink.(chronicleDocumentSink); ok {
		receipt, err = originSink.PublishDocumentCaptureWithChronicleOrigin(writeCtx, summary, s.documentOrigin)
	} else {
		receipt, err = sink.PublishDocumentCapture(writeCtx, summary)
	}
	if err != nil && !receipt.Committed {
		if errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
			return s.discardSupersededDocument()
		}
		s.closeDocument()
		return true, "", false, documentWriteError(err)
	}
	if !receipt.Committed || receipt.SourceID != "" && !validDocumentSourceID(receipt.SourceID) {
		s.closeDocument()
		return true, "", false, ErrStoreWrite
	}
	// Publication admission has returned. Cleanup uses its own bounded context,
	// outside the preference lock, and cannot suppress the committed callback.
	// Canonical owners have no stage, so cleanup is a harmless no-op there.
	defer s.closeDocument()
	if err != nil {
		s.logger.Warn("capture duplicate cleanup deferred", "operation", "capture", "result", "cleanup_pending")
	}
	state := HealthUnchanged
	if receipt.New {
		s.persisted.Add(1)
		state = HealthSaved
	} else {
		s.duplicates.Add(1)
	}
	now := time.Now()
	if s.activity != nil && receipt.SourceID != "" {
		segments, err := s.applyAcquiredActivity(writeCtx, activity.Event{Kind: activity.Seen, Monotonic: now.Sub(s.activityEpoch).Nanoseconds(), Wall: now.UTC(), SourceID: receipt.SourceID, AppID: summary.Header().AppID(), Domain: summary.Header().Domain()})
		if errors.Is(err, capture.ErrSourceAcquisitionSuperseded) {
			return true, HealthUnchanged, false, nil
		}
		if err != nil && ctx.Err() != nil {
			return true, HealthStorageError, false, ctx.Err()
		}
		if err == nil {
			s.enqueueActivity(segments)
			s.activeActivityFence = activitySourceFence{fence: s.documentFence, fenced: s.documentFenced}
			if err := s.flushPendingActivity(ctx); err != nil {
				return true, HealthStorageError, false, activityWriteError(ctx, err)
			}
		}
	}
	if s.onChange != nil {
		s.onChange()
	}
	if s.onDocument != nil {
		s.onDocument(summary, receipt.New)
	}
	if s.onChronicleDocument != nil || s.onAcquiredChronicleDocument != nil {
		var origin *chronicle.AcquisitionReceipt
		if receipt.OriginEligible {
			copy := s.documentOrigin
			origin = &copy
		}
		if s.onChronicleDocument != nil {
			s.onChronicleDocument(summary, receipt.New, receipt.SourceID, origin)
		}
		if s.onAcquiredChronicleDocument != nil {
			s.onAcquiredChronicleDocument(writeCtx, summary, receipt.New, receipt.SourceID, origin)
		}
	}
	return true, state, summary.Coverage() != capture.CaptureComplete, nil
}
func validDocumentSourceID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
func documentWriteError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.Join(ErrStoreWrite, err)
}
