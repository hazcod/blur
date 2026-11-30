package client

import (
	"context"
	"errors"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/ingest"
	"github.com/hazcod/blur/internal/preferences"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/durable"
)

type nativeCaptureStore interface {
	ingest.ObservationSink
	ingest.ActivitySink
	PutObservationAt(context.Context, capture.SanitizedObservation, time.Time) error
	RecordObservationSighting(context.Context, capture.SanitizedObservation, time.Time) error
}

type nativeChronicleOriginStore interface {
	TryChronicleAcquisition(time.Time) (chronicle.AcquisitionReceipt, bool)
	PutObservationAtWithChronicleOrigin(context.Context, capture.SanitizedObservation, time.Time, chronicle.AcquisitionReceipt) (bool, error)
	RecordObservationSightingWithChronicleOrigin(context.Context, capture.SanitizedObservation, time.Time, chronicle.AcquisitionReceipt) (bool, error)
}

type nativeActivityJournal interface {
	StageActivitySegment(context.Context, activity.Segment) error
	PeekPendingActivity(context.Context) (activity.Segment, bool, error)
	DiscardPendingActivity(context.Context, string) error
}

func (s *nativeCaptureCommitSink) StageActivitySegment(ctx context.Context, segment activity.Segment) error {
	err := s.admit(ctx, segment.AppID, segment.Domain, func(ctx context.Context) error {
		if journal, ok := s.store.(nativeActivityJournal); ok {
			return journal.StageActivitySegment(ctx, segment)
		}
		// Older adapters can acknowledge only an actual durable write. There is
		// no pending receipt to replay in this fallback.
		return s.store.PutActivitySegment(ctx, segment)
	})
	var rejected *capture.CaptureError
	if errors.As(err, &rejected) && rejected.Code == capture.Excluded {
		return &storage.StoreError{Code: storage.Invalid}
	}
	return err
}

func (s *nativeCaptureCommitSink) PeekPendingActivity(ctx context.Context) (activity.Segment, bool, error) {
	if s == nil || s.store == nil || ctx == nil {
		return activity.Segment{}, false, ErrNotConfigured
	}
	if journal, ok := s.store.(nativeActivityJournal); ok {
		return journal.PeekPendingActivity(ctx)
	}
	return activity.Segment{}, false, nil
}

func (s *nativeCaptureCommitSink) DiscardPendingActivity(ctx context.Context, id string) error {
	if s == nil || s.store == nil || ctx == nil {
		return ErrNotConfigured
	}
	if journal, ok := s.store.(nativeActivityJournal); ok {
		return journal.DiscardPendingActivity(ctx, id)
	}
	return nil
}

// Linearizes native capture admission and each encrypted write with preferences
// Save, including duplicate visits and pending activity. No raw text is handled.
type nativeCaptureCommitSink struct {
	store       nativeCaptureStore
	preferences *preferences.Store
}

type nativeDocumentStore interface {
	BeginCapture(context.Context, capture.CaptureHeader) error
	AppendCaptureParts(context.Context, capture.CaptureHeader, []capture.CapturePart) error
	PublishCaptureWithSourceReceipt(context.Context, capture.CaptureSummary) (durable.CapturePublicationReceipt, error)
	DiscardCaptureStage(context.Context, string) error
}

func (s *nativeCaptureCommitSink) BeginCapture(ctx context.Context, header capture.CaptureHeader) error {
	return s.admit(ctx, header.AppID(), header.Domain(), func(ctx context.Context) error {
		store, ok := s.store.(nativeDocumentStore)
		if !ok {
			return ErrNotConfigured
		}
		return store.BeginCapture(ctx, header)
	})
}
func (s *nativeCaptureCommitSink) AppendCaptureParts(ctx context.Context, header capture.CaptureHeader, parts []capture.CapturePart) error {
	return s.admit(ctx, header.AppID(), header.Domain(), func(ctx context.Context) error {
		store, ok := s.store.(nativeDocumentStore)
		if !ok {
			return ErrNotConfigured
		}
		return store.AppendCaptureParts(ctx, header, parts)
	})
}
func (s *nativeCaptureCommitSink) PublishDocumentCapture(ctx context.Context, summary capture.CaptureSummary) (receipt ingest.DocumentPublication, err error) {
	err = s.admit(ctx, summary.Header().AppID(), summary.Header().Domain(), func(ctx context.Context) error {
		store, ok := s.store.(nativeDocumentStore)
		if !ok {
			return ErrNotConfigured
		}
		committed, err := store.PublishCaptureWithSourceReceipt(ctx, summary)
		receipt = ingest.DocumentPublication{Committed: committed.Committed, New: committed.New, SourceID: committed.SourceID}
		return err
	})
	return receipt, err
}
func (s *nativeCaptureCommitSink) PublishDocumentCaptureWithChronicleOrigin(ctx context.Context, summary capture.CaptureSummary, origin chronicle.AcquisitionReceipt) (receipt ingest.DocumentPublication, err error) {
	err = s.admit(ctx, summary.Header().AppID(), summary.Header().Domain(), func(ctx context.Context) error {
		store, ok := s.store.(interface {
			PublishCaptureWithChronicleOrigin(context.Context, capture.CaptureSummary, chronicle.AcquisitionReceipt) (durable.CapturePublicationReceipt, error)
		})
		if ok {
			committed, err := store.PublishCaptureWithChronicleOrigin(ctx, summary, origin)
			receipt = ingest.DocumentPublication{Committed: committed.Committed, New: committed.New, SourceID: committed.SourceID, OriginEligible: committed.OriginEligible}
			return err
		}
		legacy, ok := s.store.(nativeDocumentStore)
		if !ok {
			return ErrNotConfigured
		}
		committed, err := legacy.PublishCaptureWithSourceReceipt(ctx, summary)
		receipt = ingest.DocumentPublication{Committed: committed.Committed, New: committed.New, SourceID: committed.SourceID}
		return err
	})
	return receipt, err
}

func (s *nativeCaptureCommitSink) DiscardCaptureStage(ctx context.Context, captureID string) error {
	// Cleanup must also run after capture was paused or its target excluded.
	if s == nil || s.store == nil || ctx == nil {
		return ErrNotConfigured
	}
	store, ok := s.store.(nativeDocumentStore)
	if !ok {
		return ErrNotConfigured
	}
	cleanup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return store.DiscardCaptureStage(cleanup, captureID)
}

func (s *nativeCaptureCommitSink) EncryptedAtRest() bool {
	return s != nil && s.store != nil && s.store.EncryptedAtRest()
}
func (s *nativeCaptureCommitSink) admit(ctx context.Context, app, domain string, write func(context.Context) error) error {
	if s == nil || s.store == nil || s.preferences == nil || ctx == nil {
		return &capture.CaptureError{Code: capture.Excluded}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := s.preferences.WithConfig(ctx, func(config preferences.Config) error {
		if !config.CaptureEnabled || !capture.TargetAllowed(captureExclusionsFromPreferences(config), app, domain) {
			return &capture.CaptureError{Code: capture.Excluded}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return write(ctx)
	})
	return err
}
func (s *nativeCaptureCommitSink) PutObservation(ctx context.Context, o capture.SanitizedObservation) error {
	return s.admit(ctx, o.AppID(), o.Domain(), func(ctx context.Context) error { return s.store.PutObservation(ctx, o) })
}
func (s *nativeCaptureCommitSink) PutObservationAt(ctx context.Context, o capture.SanitizedObservation, at time.Time) error {
	return s.admit(ctx, o.AppID(), o.Domain(), func(ctx context.Context) error { return s.store.PutObservationAt(ctx, o, at) })
}
func (s *nativeCaptureCommitSink) RecordObservationSighting(ctx context.Context, o capture.SanitizedObservation, at time.Time) error {
	return s.admit(ctx, o.AppID(), o.Domain(), func(ctx context.Context) error { return s.store.RecordObservationSighting(ctx, o, at) })
}
func (s *nativeCaptureCommitSink) TryChronicleAcquisition(at time.Time) (chronicle.AcquisitionReceipt, bool) {
	if s == nil || s.store == nil {
		return chronicle.AcquisitionReceipt{}, false
	}
	if store, ok := s.store.(nativeChronicleOriginStore); ok {
		return store.TryChronicleAcquisition(at)
	}
	return chronicle.AcquisitionReceipt{}, false
}
func (*nativeCaptureCommitSink) UseSourceAcquisitionFence() {}
func (s *nativeCaptureCommitSink) TrySourceAcquisitionFence() (capture.SourceAcquisitionFence, bool) {
	if s != nil {
		if store, ok := s.store.(*durable.Store); ok {
			return store.TrySourceAcquisitionFence()
		}
	}
	return capture.SourceAcquisitionFence{}, false
}

func (s *nativeCaptureCommitSink) TryApplyAcquiredActivity(ctx context.Context, engine *activity.Engine, event activity.Event) ([]activity.Segment, error) {
	if s != nil {
		if store, ok := s.store.(*durable.Store); ok {
			return store.TryApplyAcquiredActivity(ctx, engine, event)
		}
	}
	return nil, capture.ErrSourceAcquisitionSuperseded
}

func (*nativeCaptureCommitSink) UseChronicleSnapshotClock() {}

func (s *nativeCaptureCommitSink) TryChronicleAcquisitionNow() (time.Time, chronicle.AcquisitionReceipt, bool) {
	if s != nil {
		// Use the direct store only: a wrapper embedding it may restrict the
		// timestamped method while accidentally promoting the clocked method.
		if store, ok := s.store.(*durable.Store); ok {
			return store.TryChronicleAcquisitionNow()
		}
	}
	at := time.Now().UTC()
	receipt, ok := s.TryChronicleAcquisition(at)
	return at, receipt, ok
}
func (s *nativeCaptureCommitSink) PutObservationAtWithChronicleOrigin(ctx context.Context, o capture.SanitizedObservation, at time.Time, receipt chronicle.AcquisitionReceipt) (eligible bool, err error) {
	err = s.admit(ctx, o.AppID(), o.Domain(), func(ctx context.Context) error {
		if store, ok := s.store.(nativeChronicleOriginStore); ok {
			var err error
			eligible, err = store.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt)
			return err
		}
		return s.store.PutObservationAt(ctx, o, at)
	})
	return eligible, err
}
func (s *nativeCaptureCommitSink) RecordObservationSightingWithChronicleOrigin(ctx context.Context, o capture.SanitizedObservation, at time.Time, receipt chronicle.AcquisitionReceipt) (eligible bool, err error) {
	err = s.admit(ctx, o.AppID(), o.Domain(), func(ctx context.Context) error {
		if store, ok := s.store.(nativeChronicleOriginStore); ok {
			var err error
			eligible, err = store.RecordObservationSightingWithChronicleOrigin(ctx, o, at, receipt)
			return err
		}
		return s.store.RecordObservationSighting(ctx, o, at)
	})
	return eligible, err
}
func (s *nativeCaptureCommitSink) PutActivitySegment(ctx context.Context, segment activity.Segment) error {
	err := s.admit(ctx, segment.AppID, segment.Domain, func(ctx context.Context) error { return s.store.PutActivitySegment(ctx, segment) })
	var rejected *capture.CaptureError
	if errors.As(err, &rejected) && rejected.Code == capture.Excluded {
		// Permanent rejection drops pending activity rather than resurrecting it if
		// the app/domain becomes allowed again later.
		return &storage.StoreError{Code: storage.Invalid}
	}
	return err
}

// Keep the journal's transactional presence check under the same capture
// preference admission as a normal activity publication.
func (s *nativeCaptureCommitSink) AtomicPendingActivityOwner() any {
	if s == nil {
		return nil
	}
	if _, ok := s.store.(*durable.Store); ok {
		return s
	}
	return nil
}

func (s *nativeCaptureCommitSink) DiscardPendingActivityIfMatch(ctx context.Context, segment activity.Segment) error {
	if s == nil || s.store == nil || ctx == nil {
		return ErrNotConfigured
	}
	store, ok := s.store.(*durable.Store)
	if !ok {
		return ErrNotConfigured
	}
	return store.DiscardPendingActivityIfMatch(ctx, segment)
}

func (s *nativeCaptureCommitSink) PutPendingActivitySegment(ctx context.Context, segment activity.Segment) error {
	err := s.admit(ctx, segment.AppID, segment.Domain, func(ctx context.Context) error {
		if store, ok := s.store.(*durable.Store); ok {
			return store.PutPendingActivitySegment(ctx, segment)
		}
		return ErrNotConfigured
	})
	var rejected *capture.CaptureError
	if errors.As(err, &rejected) && rejected.Code == capture.Excluded {
		return &storage.StoreError{Code: storage.Invalid}
	}
	return err
}

// The final native acquisition runs under the same Save mutex as commits.
// A preference change during AX verification is checked before any pixels;
// once Save returns no capture admitted under the old policy can still begin.
// Pause/deletion cancellation remains independent of this preference mutex.
func nativeCaptureVisualAdmission(store *preferences.Store) func(context.Context, string, string, func(context.Context) error) error {
	return func(ctx context.Context, app, domain string, read func(context.Context) error) error {
		if store == nil || ctx == nil || read == nil {
			return &capture.CaptureError{Code: capture.Excluded}
		}
		return store.WithConfig(ctx, func(config preferences.Config) error {
			if !config.CaptureEnabled || !capture.TargetAllowed(captureExclusionsFromPreferences(config), app, domain) {
				return &capture.CaptureError{Code: capture.Excluded}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return read(ctx)
		})
	}
}
