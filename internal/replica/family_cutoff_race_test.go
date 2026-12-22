package replica

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type familyCutoffRaceStore struct {
	*durable.Store
	covered   bool
	retention bool
}

func (s *familyCutoffRaceStore) ApplyReplicaCapturePart(ctx context.Context, summary capture.CaptureSummary, _ string, _ capture.CapturePart) error {
	cutoff := summary.Header().CapturedAt().Add(time.Hour)
	if !s.covered {
		cutoff = summary.Header().CapturedAt().Add(-time.Hour)
	}
	if s.retention {
		if _, err := s.DeleteCapturesBefore(ctx, &cutoff, nil); err != nil {
			return err
		}
	} else {
		if err := s.RecordTombstone(ctx, durable.Tombstone{SourceID: summary.Header().FamilyID(), At: cutoff}); err != nil {
			return err
		}
	}
	return durable.ErrSourceDeleted
}

func TestImporterChecksExactFamilyCoverageAfterCutoffRace(t *testing.T) {
	for _, retention := range []bool{false, true} {
		for _, covered := range []bool{true, false} {
			t.Run(map[bool]string{true: "retention", false: "family"}[retention]+"/"+map[bool]string{true: "covered", false: "newer_than_cutoff"}[covered], func(t *testing.T) {
				ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "family cutoff race")
				source, target := newDevice(t, folder, key), newDevice(t, folder, key)
				publishConsentTestCapture(t, source)
				if err := source.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
					t.Fatal(err)
				}
				drainExport(t, source)
				target.im.Store = &familyCutoffRaceStore{Store: target.store, covered: covered, retention: retention}
				_, err := target.im.Run(ctx)
				got := target.state.Get().CaptureImported[source.state.Get().DeviceID]
				if covered && (err != nil || got == 0) {
					t.Fatalf("covered race not skipped: cursor=%d err=%v", got, err)
				}
				if !covered && (!errors.Is(err, ErrImportFailed) || got != 0) {
					t.Fatalf("uncovered error skipped: cursor=%d err=%v", got, err)
				}
			})
		}
	}
}
