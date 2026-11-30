package chronicle_test

import (
	"context"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/durable"
	"time"
)

// putTestChronicle creates a fixture through the production authority path.
func putTestChronicle(s *durable.Store, ctx context.Context, row chronicle.Summary) error {
	receipt, err := s.BeginChronicleGeneration(ctx, row.HourID)
	if err != nil {
		return err
	}
	var evidence []chronicle.Evidence
	for _, id := range row.DependencyIDs() {
		source, found, err := storage.ReadSourceEvidence(ctx, s, id)
		if err != nil {
			return err
		}
		if !found {
			return &storage.StoreError{Code: storage.Invalid}
		}
		item, err := chronicle.NewSourceEvidence(source, row.Start.Add(time.Minute), 1)
		if err != nil {
			return err
		}
		evidence = append(evidence, item)
	}
	_, proof, err := s.PrepareChronicleEvidence(ctx, receipt, evidence)
	if err != nil {
		return err
	}
	return s.PutPreparedChronicle(ctx, row, receipt, proof)
}
