package durable

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
)

type acquisitionBeginner interface {
	BeginChronicleAcquisition(context.Context, time.Time) (chronicle.AcquisitionReceipt, error)
}

func TestChronicleAcquisitionKeepsEpochSnapshotAtomic(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 17, 0, 0, time.UTC)
	hour := observationTimelineHourID(at)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			if err := s.DeleteChronicle(ctx, hour); err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 24; i++ {
			receipt, err := s.BeginChronicleAcquisition(ctx, at)
			if err != nil {
				errs <- err
				return
			}
			if receipt.Generation.Hour != receipt.ExplicitHour {
				errs <- errors.New("receipt combined epochs from different deletion transactions")
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestChronicleAcquisitionDoesNotReturnPartialCorruptReceipt(t *testing.T) {
	for _, corrupt := range []struct{ namespace, key string }{
		{chronicleExplicitErasureNS, "all"},
		{chronicleExplicitErasureNS, "hour:20261129T12Z"},
		{chronicleGenerationNS, "all"},
		{chronicleGenerationNS, "hour:20261129T12Z"},
	} {
		t.Run(corrupt.namespace+"/"+corrupt.key, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			at := time.Date(2026, 11, 29, 12, 17, 0, 0, time.UTC)
			if err := s.Update(ctx, func(tx *Tx) error {
				return tx.putIndexRecord(corrupt.namespace, corrupt.key, []byte("invalid"))
			}); err != nil {
				t.Fatal(err)
			}
			receipt, err := s.BeginChronicleAcquisition(ctx, at)
			if !errors.Is(err, ErrCorrupt) || receipt != (chronicle.AcquisitionReceipt{}) {
				t.Fatalf("corrupt epoch returned receipt %+v, %v", receipt, err)
			}
		})
	}
}

func TestChronicleAcquisitionSurvivesReopenAndIgnoresRollupErasure(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x78)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 29, 12, 17, 0, 0, time.UTC)
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(at)); err != nil {
		t.Fatal(err)
	}
	before, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAllChronicleRollups(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if receipt, err := s.BeginChronicleAcquisition(ctx, at); err == nil || receipt != (chronicle.AcquisitionReceipt{}) {
		t.Fatalf("closed store returned receipt %+v, %v", receipt, err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	after, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil || before != after {
		t.Fatalf("receipt changed after reopen or rollup erasure: before=%+v after=%+v err=%v", before, after, err)
	}
}

func acquisitionBegin(ctx context.Context, t *testing.T, s *Store, at time.Time) (chronicle.AcquisitionReceipt, error) {
	t.Helper()
	provider, ok := any(s).(acquisitionBeginner)
	if !ok {
		t.Fatal("store does not supply pre-acquisition deletion authority")
	}
	return provider.BeginChronicleAcquisition(ctx, at)
}

func TestChronicleAcquisitionSnapshotsExplicitAndGenerationEpochs(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 13, 17, 0, 123, time.FixedZone("CET", 3600))
	hour := observationTimelineHourID(at)
	first, err := acquisitionBegin(ctx, t, s, at)
	if err != nil || first.Generation.HourID != hour || first.Generation.Store != s.state.storeID || !first.NotBefore.Equal(at) || first.ExplicitGlobal != 0 || first.ExplicitHour != 0 {
		t.Fatalf("first receipt: %+v, %v", first, err)
	}
	if err := s.DeleteChronicle(ctx, hour); err != nil {
		t.Fatal(err)
	}
	after, err := acquisitionBegin(ctx, t, s, at.Add(time.Minute))
	if err != nil || after.ExplicitHour != 1 || after.ExplicitGlobal != 0 || after.Generation.Hour == first.Generation.Hour {
		t.Fatalf("receipt after hour deletion: %+v, %v", after, err)
	}
	other, err := acquisitionBegin(ctx, t, s, at.Add(time.Hour))
	if err != nil || other.ExplicitHour != 0 || other.Generation.HourID == hour {
		t.Fatalf("unrelated hour: %+v, %v", other, err)
	}
	secondStore := openReplicaTestStore(t)
	different, err := acquisitionBegin(ctx, t, secondStore, at)
	if err != nil || different.Generation.Store == first.Generation.Store {
		t.Fatalf("store identity not bound: %+v, %v", different, err)
	}
}

func TestChronicleAcquisitionRejectsPendingBulkAndInvalidInputs(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 17, 0, 0, time.UTC)
	var invalid *storage.StoreError
	var missing context.Context // A caller without a context is refused.
	if _, err := acquisitionBegin(missing, t, s, at); !errors.As(err, &invalid) || invalid.Code != storage.Invalid {
		t.Fatalf("nil context: %v", err)
	}
	invalid = nil
	if _, err := acquisitionBegin(ctx, t, s, time.Time{}); !errors.As(err, &invalid) || invalid.Code != storage.Invalid {
		t.Fatalf("zero time: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := acquisitionBegin(canceled, t, s, at); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: %v", err)
	}
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if receipt, err := acquisitionBegin(ctx, t, s, at); !errors.Is(err, chronicle.ErrGenerationSuperseded) || receipt != (chronicle.AcquisitionReceipt{}) {
		t.Fatalf("pending bulk erase returned receipt %+v, %v", receipt, err)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	receipt, err := acquisitionBegin(ctx, t, s, at)
	if err != nil || receipt.ExplicitGlobal != 2 {
		t.Fatalf("receipt after bulk requests: %+v, %v", receipt, err)
	}
}
