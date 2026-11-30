package durable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

func TestPrepareChronicleRejectsDetachedMultipartText(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "after deletion"}[deleted], func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
			if deleted {
				if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
					t.Fatal(err)
				}
			}
			origin, err := s.BeginChronicleAcquisition(ctx, start.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			original := strings.Repeat("a", 2048)
			forgedText := strings.Repeat("b", len(original))
			h, parts, summary := makeStoredCapture(t, original, start.Add(2*time.Minute))
			stageStoredCapture(t, s, h, parts)
			pub, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, origin)
			if err != nil {
				t.Fatal(err)
			}
			drainCaptureIndex(t, s)
			encoded, err := capture.MarshalAuthenticatedCapturePart(parts[0])
			if err != nil {
				t.Fatal(err)
			}
			var record struct {
				Digest  string          `json:"digest"`
				Payload json.RawMessage `json:"payload"`
			}
			if err = json.Unmarshal(encoded, &record); err != nil {
				t.Fatal(err)
			}
			payload := strings.Replace(string(record.Payload), original, forgedText, 1)
			digest := sha256.Sum256(append([]byte("blur.document.part.v1\x00"), []byte(payload)...))
			encoded = []byte(strings.Replace(strings.Replace(string(encoded), original, forgedText, 1), record.Digest, hex.EncodeToString(digest[:]), 1))
			detached, err := capture.RestoreAuthenticatedCapturePart(encoded)
			if err != nil {
				t.Fatal(err)
			}
			source, err := capture.CapturePartEvidence(summary, detached, pub.Edition.Publication)
			if err != nil {
				t.Fatal(err)
			}
			evidence, err := chronicle.NewSourceEvidence(source, start.Add(2*time.Minute), 1)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = s.PrepareChronicleEvidence(ctx, origin.Generation, []chronicle.Evidence{evidence})
			if !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatalf("detached forged source accepted: %v", err)
			}
		})
	}
}

func TestPreparedChronicleRejectsRecreatedSourceWithoutPriorHourErasure(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, a, b, _ := followupDependencyFixture(t, s, true)
	origin, err := s.BeginChronicleGeneration(ctx, row.HourID)
	if err != nil {
		t.Fatal(err)
	}
	var items []chronicle.Evidence
	for _, src := range []capture.SanitizedObservation{a, b} {
		e, err := chronicle.NewEvidence(src, row.Start.Add(10*time.Minute), 1)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, e)
	}
	_, proof, err := s.PrepareChronicleEvidence(ctx, origin, items)
	if err != nil {
		t.Fatal(err)
	}
	if proof == nil {
		t.Fatal("no source incarnation proof for ordinary recap")
	}
	if err := s.DeleteObservationRecord(ctx, a.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, a, row.Start.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPreparedChronicle(ctx, row, origin, proof); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatalf("recreated source admitted: %v", err)
	}
}

func TestPreparedChronicleUsesActualCurrentVisitAfterRecreation(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("reader.app", "", "Synthetic queued source", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, source, start.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
	if err != nil {
		t.Fatal(err)
	}
	old, err := chronicle.NewEvidence(source, start.Add(10*time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, source, start.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	prepared, proof, err := s.PrepareChronicleEvidence(ctx, receipt, []chronicle.Evidence{old})
	if err != nil {
		t.Fatal(err)
	}
	if proof == nil || !prepared[0].At.Equal(start.Add(20*time.Minute)) {
		t.Fatalf("prepared old visit: %#v", prepared)
	}
}

func TestPrepareChronicleRequiresCurrentVisitInRequestedHour(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("reader.app", "", "A synthetic visit in another hour", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, source, start.Add(time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := chronicle.NewEvidence(source, start.Add(10*time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PrepareChronicleEvidence(ctx, receipt, []chronicle.Evidence{claimed}); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatalf("source with no visit in hour accepted: %v", err)
	}
}

func TestPrepareChronicleUsesLatestGenuineVisit(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("reader.app", "", "A synthetic revisited source", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, source, start.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordObservationSighting(ctx, source, start.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
	if err != nil {
		t.Fatal(err)
	}
	old, err := chronicle.NewEvidence(source, start.Add(10*time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	prepared, _, err := s.PrepareChronicleEvidence(ctx, receipt, []chronicle.Evidence{old})
	if err != nil {
		t.Fatal(err)
	}
	if !prepared[0].At.Equal(start.Add(30 * time.Minute)) {
		t.Fatalf("did not use actual latest visit: %v", prepared[0].At)
	}
}
