package durable

import (
	"context"
	"errors"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/power"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"strings"
	"testing"
	"time"
)

type testedEvidenceAuthority interface {
	PrepareChronicleEvidence(context.Context, chronicle.GenerationReceipt, []chronicle.Evidence) ([]chronicle.Evidence, any, error)
	PutPreparedChronicle(context.Context, chronicle.Summary, chronicle.GenerationReceipt, any) error
}

func TestGenerationReceiptCannotAuthorizeOldEvidence(t *testing.T) {
	for _, mode := range []string{"hour", "all"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			row, a, b, _ := followupDependencyFixture(t, s, true)
			var err error
			if mode == "hour" {
				err = s.DeleteChronicle(ctx, row.HourID)
			} else {
				err = s.DeleteAllChronicles(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			origin, err := s.BeginChronicleAcquisition(ctx, row.Start.Add(19*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutPreparedChronicle(ctx, row, origin.Generation, nil); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatalf("old evidence accepted: %v", err)
			}
			aa, _ := chronicle.NewEvidence(a, row.Start.Add(10*time.Minute), 1)
			bb, _ := chronicle.NewEvidence(b, row.Start.Add(10*time.Minute), 1)
			auth, ok := any(s).(testedEvidenceAuthority)
			if !ok {
				t.Fatal("exact evidence preparation unavailable")
			}
			if _, _, err := auth.PrepareChronicleEvidence(ctx, origin.Generation, []chronicle.Evidence{aa, bb}); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatalf("old inputs prepared: %v", err)
			}
			if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, a, row.Start.Add(20*time.Minute), origin); err != nil || !ok {
				t.Fatalf("visit a: %v %v", ok, err)
			}
			if _, _, err := auth.PrepareChronicleEvidence(ctx, origin.Generation, []chronicle.Evidence{aa, bb}); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatalf("old uncited input prepared: %v", err)
			}
			if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, b, row.Start.Add(20*time.Minute), origin); err != nil || !ok {
				t.Fatalf("visit b: %v %v", ok, err)
			}
			prepared, proof, err := auth.PrepareChronicleEvidence(ctx, origin.Generation, []chronicle.Evidence{aa, bb})
			if err != nil {
				t.Fatalf("prepare fresh visits: %v", err)
			}
			for _, v := range prepared {
				if !v.At.Equal(row.Start.Add(20 * time.Minute)) {
					t.Fatalf("old time was not refreshed: %v", v.At)
				}
			}
			if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, a, row.Start.Add(21*time.Minute), origin); err != nil || !ok {
				t.Fatalf("later visit a: %v %v", ok, err)
			}
			if err := auth.PutPreparedChronicle(ctx, row, origin.Generation, proof); err != nil {
				t.Fatalf("later visit invalidated fresh input: %v", err)
			}
			if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
				t.Fatal(err)
			}
			if err := auth.PutPreparedChronicle(ctx, row, origin.Generation, proof); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatalf("deleted prepared input accepted: %v", err)
			}
		})
	}
}

func TestChronicleInputAuthorityRejectsSchema20Reader(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x72)
	fixture := writeProcessingSchemaVersion(t, path, key, 20)
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if s.state.schemaVer < 21 {
		t.Fatalf("schema %d does not reject vulnerable readers", s.state.schemaVer)
	}
	assertProcessingSchemaHistory(t, s, fixture)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	defer func(close func() error) { _ = close() }(old.Close)
	if err := old.readIdentityWithSchemaLimit(ctx, 20); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("schema 20 accepted: %v", err)
	}
}

func TestPreparedChronicleRejectsDeletedAndRecreatedSource(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, a, b, _ := followupDependencyFixture(t, s, true)
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	origin, err := s.BeginChronicleAcquisition(ctx, row.Start.Add(19*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var items []chronicle.Evidence
	for _, src := range []capture.SanitizedObservation{a, b} {
		if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, src, row.Start.Add(20*time.Minute), origin); err != nil || !ok {
			t.Fatalf("visit: %v %v", ok, err)
		}
		e, _ := chronicle.NewEvidence(src, row.Start.Add(20*time.Minute), 1)
		items = append(items, e)
	}
	_, proof, err := s.PrepareChronicleEvidence(ctx, origin.Generation, items)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObservationRecord(ctx, a.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, a, row.Start.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPreparedChronicle(ctx, row, origin.Generation, proof); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatalf("recreated source admitted: %v", err)
	}
}

func TestPreparedChroniclePreservesFreshMultipartEvidence(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	text := "A synthetic multipart source retained through recap deletion."
	h, parts, old := makeStoredCapture(t, text, start.Add(time.Second))
	stageStoredCapture(t, s, h, parts)
	if _, err := s.PublishCapture(ctx, old); err != nil {
		t.Fatal(err)
	}
	drainCaptureIndex(t, s)
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
		t.Fatal(err)
	}
	origin, err := s.BeginChronicleAcquisition(ctx, start.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	h, parts, fresh := makeStoredCapture(t, text, start.Add(time.Minute+time.Second))
	stageStoredCapture(t, s, h, parts)
	publication, err := s.PublishCaptureWithChronicleOrigin(ctx, fresh, origin)
	if err != nil || !publication.OriginEligible {
		t.Fatalf("fresh multipart: %+v %v", publication, err)
	}
	drainCaptureIndex(t, s)
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil || len(hour.Evidence) == 0 {
		t.Fatalf("fresh evidence missing: %+v %v", hour, err)
	}
	prepared, proof, err := s.PrepareChronicleEvidence(ctx, origin.Generation, hour.Evidence)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := chronicle.PackHour(chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: prepared})
	if err != nil {
		t.Fatal(err)
	}
	row := chronicle.Summary{HourID: packed.HourID, Start: start, End: start.Add(time.Hour), Text: "Synthetic recap.", SourceIDs: packed.SourceIDs}
	if err := s.PutPreparedChronicle(ctx, row, origin.Generation, proof); err != nil {
		t.Fatalf("fresh multipart refused: %v", err)
	}
}

type authorityModel struct{ got time.Time }

func (m *authorityModel) CountInputTokens(_ context.Context, packed chronicle.Packed) (int, error) {
	m.got = packed.Evidence[0].At
	return 10, nil
}
func (m *authorityModel) Generate(_ context.Context, p chronicle.Packed, _ int) (chronicle.Summary, error) {
	return chronicle.Summary{HourID: p.HourID, Start: p.Start, End: p.End, Text: "New recap", SourceIDs: p.SourceIDs}, nil
}

type authorityPolicy struct{}

func (authorityPolicy) Effective(context.Context) (power.Effective, error) {
	return power.Resolve(power.Config{Mode: power.Balanced}, power.SystemState{})
}

func TestWorkerSendsPreparedFreshVisitToModel(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, a, b, _ := followupDependencyFixture(t, s, true)
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	origin, err := s.BeginChronicleAcquisition(ctx, row.Start.Add(19*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	fresh := row.Start.Add(20 * time.Minute)
	if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, a, fresh, origin); err != nil || !ok {
		t.Fatalf("fresh visit: %v %v", ok, err)
	}
	if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, b, fresh, origin); err != nil || !ok {
		t.Fatalf("fresh visit b: %v %v", ok, err)
	}
	old, _ := chronicle.NewEvidence(a, row.Start.Add(10*time.Minute), 1)
	oldB, _ := chronicle.NewEvidence(b, row.Start.Add(11*time.Minute), 1)
	model := &authorityModel{}
	w := chronicle.NewWorker(s, authorityPolicy{}, model, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	hour := chronicle.Hour{Start: row.Start, End: row.End, Evidence: []chronicle.Evidence{old, oldB}, Generation: &origin.Generation}
	if err := w.Process(ctx, hour); err != nil {
		t.Fatal(err)
	}
	if !model.got.Equal(fresh) {
		t.Fatalf("model received stale visit: %v", model.got)
	}
	got, found, err := s.GetChronicle(ctx, row.HourID)
	if err != nil || !found || !strings.HasPrefix(got.Text, "New recap") {
		t.Fatalf("stored: %+v %v %v", got, found, err)
	}
}
