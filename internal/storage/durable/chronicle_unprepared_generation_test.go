package durable

import (
	"context"
	"errors"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"testing"
	"time"
)

func TestAuditUnpreparedGenerationAfterDeleteRecreate(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "", "Synthetic queued source", 1024)
	if err := s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err = s.PutObservationAt(ctx, o, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	row := chronicle.Summary{HourID: receipt.HourID, Start: start, End: start.Add(time.Hour), Text: "Old synthetic generated summary", SourceIDs: []string{o.ContentID()}}
	if err = s.PutPreparedChronicle(ctx, row, receipt, nil); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatalf("unprepared stale generation was not rejected: %v", err)
	}
}
