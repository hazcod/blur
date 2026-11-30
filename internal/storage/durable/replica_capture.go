package durable

import (
	"bytes"
	"context"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// replicaCaptureEditionKey carries an authenticated edition only within the
// bounded source write. Its cutoff must be rechecked inside each transaction.
type replicaCaptureEditionKey struct{}

// ReplicaCaptureDeletionCovers checks the same edition, family and retention
// authorities used by capture admission for this exact authenticated summary.
func (s *Store) ReplicaCaptureDeletionCovers(ctx context.Context, summary capture.CaptureSummary) (bool, error) {
	if ctx == nil || summary.Validate() != nil {
		return false, &storage.StoreError{Code: storage.Invalid}
	}
	var covered bool
	err := s.view(ctx, func(r bolt.Reader) error {
		for _, id := range []string{summary.ContentID(), summary.Header().FamilyID()} {
			var err error
			covered, err = s.deletionCoversReader(r, id, summary.Header().CapturedAt())
			if err != nil || covered {
				return err
			}
		}
		var err error
		covered, err = s.captureRetentionCoversReader(r, summary.Header().CapturedAt())
		return err
	})
	return covered, err
}

func (tx *Tx) checkReplicaCaptureAdmissionLocked(ctx context.Context, header capture.CaptureHeader) error {
	if id, ok := ctx.Value(replicaCaptureEditionKey{}).(string); ok {
		return tx.checkSourceAdmissionLocked(id, header.CapturedAt())
	}
	return nil
}

// ApplyReplicaCapturePart idempotently stages one authenticated origin part.
// It publishes only after the complete summary root and part count validate,
// preserving the origin publication token that participates in every source
// ID. It is the durable write primitive used by the capture sidecar importer.
func (s *Store) ApplyReplicaCapturePart(ctx context.Context, summary capture.CaptureSummary, publication string, part capture.CapturePart) error {
	return s.applyReplicaCapturePart(ctx, summary, publication, part, nil)
}

func (s *Store) applyReplicaCapturePart(ctx context.Context, summary capture.CaptureSummary, publication string, part capture.CapturePart, afterPreflight func() error) error {
	if ctx == nil || summary.Validate() != nil || !validHash(publication) || part.Validate() != nil || part.CaptureID() != summary.Header().CaptureID() || part.Index() >= summary.PartCount() {
		return &storage.StoreError{Code: storage.Invalid}
	}
	header, summary, part, err := capture.AdmitAuthenticatedReplicaPart(summary, part)
	if err != nil {
		return &storage.StoreError{Code: storage.Invalid}
	}
	covered, err := s.ReplicaCaptureDeletionCovers(ctx, summary)
	if err != nil {
		return err
	}
	if covered {
		return nil
	}
	if afterPreflight != nil {
		if err := afterPreflight(); err != nil {
			return err
		}
	}
	ctx = context.WithValue(ctx, replicaCaptureEditionKey{}, summary.ContentID())
	if edition, found, err := s.GetCapture(ctx, summary.ContentID()); err != nil {
		return err
	} else if found {
		if edition.Publication != publication || edition.Summary.Root() != summary.Root() || edition.Summary.PartCount() != summary.PartCount() {
			return ErrCaptureConflict
		}
		page, err := s.ReadCapturePartsPage(ctx, storage.CapturePartsPageRequest{EditionID: summary.ContentID(), Publication: publication, After: part.Index() - 1, Limit: 1})
		if err != nil {
			return err
		}
		if len(page.Parts) != 1 || page.Parts[0].Index() != part.Index() {
			return ErrCaptureConflict
		}
		stored, err := capture.MarshalAuthenticatedCapturePart(page.Parts[0])
		if err != nil {
			return ErrCorrupt
		}
		defer clear(stored)
		incoming, err := capture.MarshalAuthenticatedCapturePart(part)
		if err != nil {
			return ErrCorrupt
		}
		defer clear(incoming)
		if !bytes.Equal(stored, incoming) {
			return ErrCaptureConflict
		}
		return nil
	}
	// Only the first part may create a stage. A missing prefix must fail
	// without leaving a private orphan that a retry or deletion cannot identify.
	if part.Index() == 0 {
		if err := s.BeginCapture(ctx, header); err != nil && err != ErrCaptureClosed {
			return err
		}
	}
	if err := s.AppendCaptureParts(ctx, header, []capture.CapturePart{part}); err != nil {
		return err
	}
	if part.Index()+1 == summary.PartCount() {
		_, err := s.publishCaptureWithPublicationHook(ctx, summary, publication, nil)
		return err
	}
	return nil
}
