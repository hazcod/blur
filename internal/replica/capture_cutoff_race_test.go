package replica

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type deletedReplicaDuringAdmission struct {
	*durable.Store
	scenario string
}

func (s *deletedReplicaDuringAdmission) ApplyReplicaCapturePart(ctx context.Context, summary capture.CaptureSummary, publication string, part capture.CapturePart) error {
	sourceID, cutoff := summary.ContentID(), summary.Header().CapturedAt().Add(time.Hour)
	switch s.scenario {
	case "later capture":
		cutoff = summary.Header().CapturedAt().Add(-time.Hour)
	case "unrelated edition":
		sourceID = strings.Repeat("a", 64)
		if sourceID == summary.ContentID() {
			sourceID = strings.Repeat("b", 64)
		}
	}
	if err := s.RecordTombstone(ctx, durable.Tombstone{SourceID: sourceID, At: cutoff}); err != nil {
		return err
	}
	if _, err := s.DeleteSourceRecordBeforeWithPrepare(ctx, sourceID, cutoff, true, nil); err != nil {
		return err
	}
	return durable.ErrSourceDeleted
}

func TestCaptureImporterClassifiesConcurrentEditionDeletion(t *testing.T) {
	for _, scenario := range []string{"matching deletion", "later capture", "unrelated edition"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "replica deletion race")
			source, target := newDevice(t, folder, key), newDevice(t, folder, key)
			id := publishConsentTestCapture(t, source)
			if err := source.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
				t.Fatal(err)
			}
			drainExport(t, source)
			target.im.Store = &deletedReplicaDuringAdmission{Store: target.store, scenario: scenario}
			result, err := target.im.Run(ctx)
			cursor := target.state.Get().CaptureImported[source.state.Get().DeviceID]
			if scenario == "matching deletion" {
				if err != nil || result.Rejected != 0 || cursor != 1 {
					t.Fatalf("covered source was not skipped cleanly: result=%+v cursor=%d err=%v", result, cursor, err)
				}
				if _, found, err := target.store.GetCapture(ctx, id); err != nil || found {
					t.Fatalf("deleted capture present: %t %v", found, err)
				}
			} else if !errors.Is(err, ErrImportFailed) || cursor != 0 {
				t.Fatalf("uncovered source was skipped: result=%+v cursor=%d err=%v", result, cursor, err)
			}
		})
	}
}
