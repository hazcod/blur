package durable

import (
	"context"
	"encoding/json"
	"math"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const chronicleGenerationNS = "chronicle-gen-v1"

func (s *Store) chronicleGenerationEpochReader(r bolt.Reader, id string) (uint64, error) {
	data, found, err := s.readIndexValueReader(r, chronicleGenerationNS, id, 32)
	if err != nil || !found {
		return 0, err
	}
	defer clear(data)
	var epoch uint64
	if json.Unmarshal(data, &epoch) != nil {
		return 0, ErrCorrupt
	}
	return epoch, nil
}

func (s *Store) chronicleGenerationReceiptReader(r bolt.Reader, hour string) (chronicle.GenerationReceipt, error) {
	receipt := chronicle.GenerationReceipt{HourID: hour, Store: s.state.storeID}
	var err error
	receipt.Global, err = s.chronicleGenerationEpochReader(r, "all")
	if err != nil {
		return receipt, err
	}
	receipt.Hour, err = s.chronicleGenerationEpochReader(r, hour)
	return receipt, err
}

func (tx *Tx) advanceChronicleGenerationEpoch(id string) error {
	epoch, err := tx.store.chronicleGenerationEpochReader(tx.writer, id)
	if err != nil {
		return err
	}
	if epoch == math.MaxUint64 {
		return ErrCorrupt
	}
	return tx.putReservedIndexRecord(chronicleGenerationNS, id, mustJSON(epoch+1))
}

// BeginChronicleGeneration binds a submitted job to both global and per-hour
// erase epochs. An active bulk erase refuses new jobs until it completes.
func (s *Store) BeginChronicleGeneration(ctx context.Context, hour string) (chronicle.GenerationReceipt, error) {
	if ctx == nil || !validChronicleHourID(hour) {
		return chronicle.GenerationReceipt{}, &storage.StoreError{Code: storage.Invalid}
	}
	var receipt chronicle.GenerationReceipt
	err := s.view(ctx, func(r bolt.Reader) error {
		j, pending, err := s.chronicleErasureReader(r)
		if err != nil {
			return err
		}
		if pending && j.Hours {
			return chronicle.ErrGenerationSuperseded
		}
		receipt, err = s.chronicleGenerationReceiptReader(r, hour)
		return err
	})
	return receipt, err
}
