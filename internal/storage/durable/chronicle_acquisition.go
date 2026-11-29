package durable

import (
	"context"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// BeginChronicleAcquisition takes a single consistent snapshot before a
// trusted caller starts capturing. Callers must retain this exact receipt
// across retries rather than claim another after acquiring the content.
// It must not be issued on behalf of already acquired or external input.
func (s *Store) BeginChronicleAcquisition(ctx context.Context, notBefore time.Time) (chronicle.AcquisitionReceipt, error) {
	if ctx == nil || !validCaptureTime(notBefore) {
		return chronicle.AcquisitionReceipt{}, &storage.StoreError{Code: storage.Invalid}
	}
	notBefore = notBefore.UTC().Round(0)
	hour := observationTimelineHourID(notBefore)
	var receipt chronicle.AcquisitionReceipt
	err := s.view(ctx, func(r bolt.Reader) error {
		journal, pending, err := s.chronicleErasureReader(r)
		if err != nil {
			return err
		}
		if pending && journal.Hours {
			return chronicle.ErrGenerationSuperseded
		}
		generation, err := s.chronicleGenerationReceiptReader(r, hour)
		if err != nil {
			return err
		}
		global, err := s.chronicleExplicitErasureEpochReader(r, "all")
		if err != nil {
			return err
		}
		local, err := s.chronicleExplicitErasureEpochReader(r, hour)
		if err != nil {
			return err
		}
		receipt = chronicle.AcquisitionReceipt{Generation: generation, ExplicitGlobal: global, ExplicitHour: local, NotBefore: notBefore}
		return nil
	})
	if err != nil {
		return chronicle.AcquisitionReceipt{}, err
	}
	return receipt, nil
}
