package chronicle_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/model"
	"github.com/hazcod/blur/internal/power"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
)

type deletingHourGenerator struct{ erase func() error }

func (g *deletingHourGenerator) CountInputTokens(context.Context, chronicle.Packed) (int, error) {
	return 10, nil
}
func (g *deletingHourGenerator) Generate(ctx context.Context, p chronicle.Packed, _ int) (chronicle.Summary, error) {
	if err := g.erase(); err != nil {
		return chronicle.Summary{}, err
	}
	return chronicle.Summary{HourID: p.HourID, Start: p.Start, End: p.End, Text: "A prior hour's recap.", SourceIDs: append([]string(nil), p.SourceIDs...)}, nil
}

func TestHourlyGenerationStartedBeforeRecapErasureCannotPublish(t *testing.T) {
	for _, mode := range []string{"all", "single"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			at := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			observation, err := capture.SanitizeObservation("editor.app", "", "A synthetic source.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutObservationAt(ctx, observation, at.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			hour := chronicle.Hour{Start: at, End: at.Add(time.Hour), Evidence: []chronicle.Evidence{{Observation: observation, At: at.Add(time.Minute), Salience: 10}}}
			hourID := "hour:" + at.Format("20060102T15Z")
			g := &deletingHourGenerator{erase: func() error {
				if mode == "all" {
					return s.DeleteAllChronicles(ctx)
				}
				return s.DeleteChronicle(ctx, hourID)
			}}
			w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			if err := w.Process(ctx, hour); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
				t.Fatal("in-flight generation was accepted after erasure", err)
			}
			if _, found, err := s.GetChronicle(ctx, hourID); err != nil || found {
				t.Fatal("pre-erasure recap was published", found, err)
			}
		})
	}
}

func TestHourlyGenerationSurvivesUnrelatedErasure(t *testing.T) {
	for _, mode := range []string{"other-hour", "rollups-only"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			o, err := capture.SanitizeObservation("editor.app", "", "Synthetic input for retained summary.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{{Observation: o, At: start.Add(time.Minute), Salience: 10}}}
			g := &deletingHourGenerator{erase: func() error {
				if mode == "rollups-only" {
					return s.DeleteAllChronicleRollups(ctx)
				}
				return s.DeleteChronicle(ctx, "hour:"+start.Add(time.Hour).Format("20060102T15Z"))
			}}
			w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			if err := w.Process(ctx, hour); err != nil {
				t.Fatal("unrelated erasure discarded valid generation", err)
			}
			if _, found, err := s.GetChronicle(ctx, "hour:"+start.Format("20060102T15Z")); err != nil || !found {
				t.Fatal("valid recap missing", found, err)
			}
		})
	}
}

func TestSourceErasureFencesOtherEvidenceForSameHour(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	a, _ := capture.SanitizeObservation("editor.app", "", "Recap to erase.", 1024)
	b, _ := capture.SanitizeObservation("editor.app", "", "Different live evidence.", 1024)
	for _, o := range []capture.SanitizedObservation{a, b} {
		if err := s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	id := "hour:" + start.Format("20060102T15Z")
	row := chronicle.Summary{HourID: id, Start: start, End: start.Add(time.Hour), Text: "The original recap.", SourceIDs: []string{a.ContentID()}}
	if err := s.PutChronicle(ctx, row); err != nil {
		t.Fatal(err)
	}
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{{Observation: b, At: start.Add(time.Minute), Salience: 10}}}
	g := &deletingHourGenerator{erase: func() error { return s.DeleteObservationRecord(ctx, a.ContentID()) }}
	w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err := w.Process(ctx, hour); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("source-driven removal did not fence generation", err)
	}
	if _, found, err := s.GetChronicle(ctx, id); err != nil || found {
		t.Fatal("recap resurrected", found, err)
	}
}

type blockingHourGenerator struct {
	entered chan struct{}
	release chan struct{}
}

func (g *blockingHourGenerator) CountInputTokens(context.Context, chronicle.Packed) (int, error) {
	return 10, nil
}
func (g *blockingHourGenerator) Generate(ctx context.Context, p chronicle.Packed, _ int) (chronicle.Summary, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-ctx.Done():
		return chronicle.Summary{}, ctx.Err()
	}
	return chronicle.Summary{HourID: p.HourID, Start: p.Start, End: p.End, Text: "A queued recap.", SourceIDs: append([]string(nil), p.SourceIDs...)}, nil
}

func TestQueuedHourlyGenerationRetainsErasureReceipt(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	a, _ := capture.SanitizeObservation("editor.app", "", "First hour.", 1024)
	b, _ := capture.SanitizeObservation("editor.app", "", "Second hour.", 1024)
	if err := s.PutObservationAt(ctx, a, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, b, start.Add(time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	hour := func(at time.Time, o capture.SanitizedObservation) chronicle.Hour {
		return chronicle.Hour{Start: at, End: at.Add(time.Hour), Evidence: []chronicle.Evidence{{Observation: o, At: at.Add(time.Minute), Salience: 10}}}
	}
	g := &blockingHourGenerator{entered: make(chan struct{}, 2), release: make(chan struct{})}
	w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err := w.Schedule(ctx, hour(start, a)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first model call did not start")
	}
	second := start.Add(time.Hour)
	if err := w.Schedule(ctx, hour(second, b)); err != nil {
		t.Fatal(err)
	}
	secondID := "hour:" + second.Format("20060102T15Z")
	if err := s.DeleteChronicle(ctx, secondID); err != nil {
		t.Fatal(err)
	}
	close(g.release)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		status := w.Status()
		if status.Queued == 0 && status.Running == 0 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("queued work did not drain")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, found, err := s.GetChronicle(ctx, secondID); err != nil || found {
		t.Fatal("queued recap resurrected", found, err)
	}
	if _, found, err := s.GetChronicle(ctx, "hour:"+start.Format("20060102T15Z")); err != nil || !found {
		t.Fatal("unrelated queued hour was lost", found, err)
	}
}

type preemptingErasureGenerator struct {
	erase  func() error
	called chan struct{}
	calls  atomic.Int32
}

func (g *preemptingErasureGenerator) CountInputTokens(context.Context, chronicle.Packed) (int, error) {
	return 10, nil
}
func (g *preemptingErasureGenerator) Generate(context.Context, chronicle.Packed, int) (chronicle.Summary, error) {
	g.calls.Add(1)
	if err := g.erase(); err != nil {
		return chronicle.Summary{}, err
	}
	select {
	case g.called <- struct{}{}:
	default:
	}
	return chronicle.Summary{}, model.ErrBackgroundPreempted
}

func TestPreemptedHourlyGenerationDoesNotAdoptNewErasureEpoch(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("editor.app", "", "Synthetic preempted hour.", 1024)
	if err := s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	id := "hour:" + start.Format("20060102T15Z")
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{{Observation: o, At: start.Add(time.Minute), Salience: 10}}}
	g := &preemptingErasureGenerator{erase: func() error { return s.DeleteChronicle(ctx, id) }, called: make(chan struct{}, 1)}
	w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err := w.Schedule(ctx, hour); err != nil {
		t.Fatal(err)
	}
	select {
	case <-g.called:
	case <-time.After(5 * time.Second):
		t.Fatal("first attempt did not run")
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		status := w.Status()
		if status.Queued == 0 && status.Running == 0 && status.State != "deferred" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("preempted job did not drain")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if got := g.calls.Load(); got != 1 {
		t.Fatalf("stale retry reached inference %d times", got)
	}
	if _, found, err := s.GetChronicle(ctx, id); err != nil || found {
		t.Fatal("preempted recap resurrected", found, err)
	}
}
