package durable

import (
	"context"
	"errors"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

type CapturePublicationReceipt struct {
	Edition        CaptureEdition
	Committed, New bool
	OriginEligible bool
	SourceID       string
}

// PublishCaptureWithSourceReceipt derives the first source identity inside the
// authenticated publication transaction, including duplicate publications.
// It commits only: callers release preference admission before draining a
// duplicate private payload with a bounded DiscardCaptureStage context.
// Unfinished private cleanup is also resumed by durable startup recovery.
func (s *Store) PublishCaptureWithSourceReceipt(ctx context.Context, summary capture.CaptureSummary) (CapturePublicationReceipt, error) {
	edition, err := s.publishCaptureWithHook(ctx, summary, nil)
	if err != nil {
		return CapturePublicationReceipt{}, err
	}
	receipt := CapturePublicationReceipt{Edition: edition, Committed: true, New: edition.created, SourceID: edition.firstSourceID}

	return receipt, nil
}

// PublishCaptureWithChronicleOrigin binds a pre-read receipt to this exact
// publication visit. An ineligible receipt never prevents ordinary capture.
func (s *Store) PublishCaptureWithChronicleOrigin(ctx context.Context, summary capture.CaptureSummary, origin chronicle.AcquisitionReceipt) (CapturePublicationReceipt, error) {
	return s.publishCaptureWithChronicleOriginHook(ctx, summary, origin, nil)
}

func (s *Store) publishCaptureWithChronicleOriginHook(ctx context.Context, summary capture.CaptureSummary, origin chronicle.AcquisitionReceipt, afterWrites func() error) (CapturePublicationReceipt, error) {
	edition, err := s.publishCaptureWithOrigin(ctx, summary, "", &origin, afterWrites)
	if errors.Is(err, ErrTransactionBudget) {
		return s.PublishCaptureWithSourceReceipt(ctx, summary)
	}
	if err != nil {
		return CapturePublicationReceipt{}, err
	}
	return CapturePublicationReceipt{Edition: edition, Committed: true, New: edition.created, SourceID: edition.firstSourceID, OriginEligible: edition.originEligible}, nil
}
