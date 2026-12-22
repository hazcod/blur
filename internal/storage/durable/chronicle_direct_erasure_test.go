package durable

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
)

// A direct writer has no acquisition evidence. It must not reconstruct an
// explicitly erased hour merely because its original sources still exist.
func TestDirectChronicleWriteCannotUndoExplicitErasure(t *testing.T) {
	for _, mode := range []string{"hour", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			row, source, _, _ := followupDependencyFixture(t, s, true)
			var err error
			switch mode {
			case "hour":
				err = s.DeleteChronicle(ctx, row.HourID)
			case "all":
				err = s.DeleteAllChronicles(ctx)
			case "unrelated":
				err = s.DeleteChronicle(ctx, "hour:20261106T01Z")
			}
			if err != nil {
				t.Fatal(err)
			}
			err = s.PutChronicle(ctx, row)
			if mode == "unrelated" {
				if err != nil {
					t.Fatal("unrelated deletion blocked the write", err)
				}
			} else {
				if !errors.Is(err, chronicle.ErrGenerationSuperseded) {
					t.Fatal("unverified write restored an erased recap", err)
				}
				if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
					t.Fatal("erased recap was restored", found, err)
				}
			}
			if _, found, err := s.GetObservation(ctx, source.ContentID()); err != nil || !found {
				t.Fatal("retained source was lost", found, err)
			}
		})
	}
}

func TestChronicleDirectWriteAfterErasureAndReopenIsRejected(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xee)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if err := s.PutChronicle(ctx, row); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("reopening allowed the direct write", err)
	}
	if err := publishChronicleAfterFreshVisits(ctx, s, row); err != nil {
		t.Fatal("post-deletion visits could not produce a fenced recap", err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || !found {
		t.Fatal("fenced recap missing", found, err)
	}
}

// Older erasure-handoff tests need a genuinely new post-deletion generation
// to prove that a stale handoff cannot remove it.
func publishChronicleAfterFreshVisits(ctx context.Context, s *Store, row chronicle.Summary) error {
	receipt, err := s.BeginChronicleAcquisition(ctx, row.Start.Add(19*time.Minute))
	if err != nil {
		return err
	}
	var evidence []chronicle.Evidence
	for _, id := range row.DependencyIDs() {
		source, found, err := s.GetObservation(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("missing fixture source %s", id)
		}
		ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, source, row.Start.Add(20*time.Minute), receipt)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("fixture visit not accepted")
		}
		item, err := chronicle.NewEvidence(source, row.Start.Add(20*time.Minute), 1)
		if err != nil {
			return err
		}
		evidence = append(evidence, item)
	}
	_, proof, err := s.PrepareChronicleEvidence(ctx, receipt.Generation, evidence)
	if err != nil {
		return err
	}
	return s.PutPreparedChronicle(ctx, row, receipt.Generation, proof)
}
