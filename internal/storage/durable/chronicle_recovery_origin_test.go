package durable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
)

func TestChronicleRecoveryUsesOnlyPostDeletionVisitsBeforeRanking(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	old, _ := capture.SanitizeObservation("reader.app", "example.com", "Old source retained for search", 512)
	if err := s.PutObservationAt(ctx, old, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
		t.Fatal(err)
	}
	eligible, _ := capture.SanitizeObservation("reader.app", "example.com", "Later verified visit that must remain visible", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, start.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	verifiedAt := start.Add(time.Minute + time.Second)
	if ok, err := s.PutObservationAtWithChronicleOrigin(ctx, eligible, verifiedAt, receipt); err != nil || !ok {
		t.Fatalf("eligible capture: %v %v", ok, err)
	}
	// A newer unproven visit must not change the proven visit time.
	if err := s.RecordObservationSighting(ctx, eligible, start.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ {
		o, _ := capture.SanitizeObservation("reader.app", "example.com", fmt.Sprintf("Unverified later source number %d", i), 512)
		if err := s.PutObservationAt(ctx, o, start.Add(40*time.Minute+time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != eligible.ContentID() || !hour.Evidence[0].At.Equal(verifiedAt) {
		t.Fatalf("recovery returned stale or omitted eligible evidence: %+v", hour.Evidence)
	}
	if !hour.SourceLimitReached {
		t.Fatal("withheld unverified sources were reported complete")
	}
	if _, found, err := s.GetObservation(ctx, old.ContentID()); err != nil || !found {
		t.Fatalf("recovery removed ordinary retained source: %v %v", found, err)
	}
}

func TestChronicleRecoveryPagesLargeSightingRecordsBeforeAndAfterRanking(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
		t.Fatal(err)
	}
	first := start.Add(time.Minute)
	times := make([]int64, maxSightingTimes)
	for i := range times {
		times[i] = first.UnixNano() + int64(i)
	}
	// Each valid node is over a MiB, so both the rejected and eligible groups
	// independently exceed a single physical transaction's 16 MiB budget.
	const eligibleCount = 14
	for i := 0; i < 2*eligibleCount; i++ {
		o, _ := capture.SanitizeObservation("reader.app", "example.com", fmt.Sprintf("Dense historical visit source %02d", i), 512)
		if err := s.PutObservationAt(ctx, o, first); err != nil {
			t.Fatal(err)
		}
		id := o.ContentID()
		if err := s.Update(ctx, func(tx *Tx) error {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			ref, found, err := tx.readIndexValueLocked(observationTimelineSourceNS, id, 64)
			if err != nil || !found {
				return ErrCorrupt
			}
			page := string(ref)
			clear(ref)
			epoch := uint64(0)
			if i < eligibleCount {
				epoch = 1
			}
			node := observationSightingHour{Page: page, Times: times, Origin: &sightingOrigin{At: times[1], Hour: epoch}}
			encoded, err := json.Marshal(node)
			if err != nil {
				return err
			}
			defer clear(encoded)
			if err := tx.putIndexValueLocked(observationSightingNS, sightingHourKey(id, observationTimelineHourID(start)), encoded); err != nil {
				return err
			}
			if err := tx.putIndexValueLocked(observationSightingNS, id, []byte(observationTimelineHourID(start))); err != nil {
				return err
			}
			latest := time.Unix(0, times[len(times)-1]).UTC()
			if err := tx.changeSightingMonthLocked(id, latest, false); err != nil {
				return err
			}
			return tx.changeTimelineVisitLocked(id, page, latest, false)
		}); err != nil {
			t.Fatal(err)
		}
	}
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil || len(hour.Evidence) != eligibleCount || !hour.SourceLimitReached {
		t.Fatalf("large origin scan: rows=%d limited=%v err=%v", len(hour.Evidence), hour.SourceLimitReached, err)
	}
	for _, item := range hour.Evidence {
		if !item.At.Equal(time.Unix(0, times[1]).UTC()) {
			t.Fatalf("unproven latest time used: %v", item.At)
		}
	}
}

func TestChronicleRecoveryRejectsDeletionAfterPolicySnapshot(t *testing.T) {
	for _, alreadyDeleted := range []bool{false, true} {
		t.Run(fmt.Sprint(alreadyDeleted), func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
			o, _ := capture.SanitizeObservation("reader.app", "example.com", "Retained source at policy transition", 512)
			if err := s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if alreadyDeleted {
				if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
					t.Fatal(err)
				}
			}
			var deletionErr error
			_, err := s.captureHourEvidence(ctx, start, func() { deletionErr = s.DeleteChronicle(ctx, observationTimelineHourID(start)) }, nil)
			if deletionErr != nil {
				t.Fatal(deletionErr)
			}
			if !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatalf("stale policy returned evidence: %v", err)
			}
		})
	}
}

func TestChronicleRecoveryBulkDeletionKeepsRetainedDocumentsSearchable(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	header, parts, summary := makeStoredCapture(t, "A retained document with an old recap", start.Add(time.Minute))
	stageStoredCapture(t, s, header, parts)
	if _, err := s.PublishCapture(ctx, summary); err != nil {
		t.Fatal(err)
	}
	drainCaptureIndex(t, s)
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil || len(hour.Evidence) != 0 || !hour.SourceLimitReached {
		t.Fatalf("untagged document was recovered: %+v %v", hour, err)
	}
	page, err := s.ListSourceEvidenceWindow(ctx, storage.ObservationWindowRequest{Start: start, End: start.Add(time.Hour), Limit: 8, MaxBytes: storage.MaxObservationPageBytes})
	if err != nil || len(page.Sources) == 0 {
		t.Fatalf("ordinary document recall changed: %+v %v", page, err)
	}
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Fresh bounded visit after bulk deletion", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, start.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.PutObservationAtWithChronicleOrigin(ctx, o, start.Add(2*time.Minute+time.Second), receipt); err != nil || !ok {
		t.Fatalf("fresh source: %v %v", ok, err)
	}
	hour, err = s.CaptureHourEvidence(ctx, start)
	if err != nil || len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != o.ContentID() || !hour.SourceLimitReached {
		t.Fatalf("fresh source did not recover: %+v %v", hour, err)
	}
}

func TestChronicleRecoveryLeavesUnrelatedHourUnchanged(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Unrelated hour source remains recoverable", 512)
	if err := s.PutObservationAt(ctx, o, start.Add(time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
		t.Fatal(err)
	}
	hour, err := s.CaptureHourEvidence(ctx, start.Add(time.Hour))
	if err != nil || len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != o.ContentID() {
		t.Fatalf("unrelated hour changed: %+v %v", hour, err)
	}
}

func TestChronicleRecoveryRetriesConcurrentWritesWithoutAdoptingDeletion(t *testing.T) {
	for _, deletion := range []bool{false, true} {
		t.Run(fmt.Sprint(deletion), func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
			if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
				t.Fatal(err)
			}
			first, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			var updateErr error
			hour, err := s.captureHourEvidence(ctx, start, nil, func() {
				calls++
				if calls != 1 {
					return
				}
				if deletion {
					updateErr = s.DeleteChronicle(ctx, observationTimelineHourID(start))
					return
				}
				o, _ := capture.SanitizeObservation("reader.app", "example.com", "Unrelated concurrent source", 512)
				updateErr = s.PutObservationAt(ctx, o, start.Add(time.Minute))
			})
			if updateErr != nil {
				t.Fatal(updateErr)
			}
			if deletion {
				if !errors.Is(err, chronicle.ErrGenerationSuperseded) {
					t.Fatalf("deletion accepted: %v", err)
				}
				return
			}
			if err != nil || calls < 2 || hour.Generation == nil || *hour.Generation != first {
				t.Fatalf("write dropped recovery: calls=%d hour=%+v err=%v", calls, hour, err)
			}
		})
	}
}

func TestChronicleRecoveryCloseDuringFilteredScan(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			_, _ = s.CaptureHourEvidence(ctx, start)
		}
	}()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
}
