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
	"github.com/hazcod/blur/internal/testdir"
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
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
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
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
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
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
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
	if err := putTestChronicle(s, ctx, row); err != nil {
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
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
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
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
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

// Recovery reads the retained source before a user erases its recap. Its
// eventual submission must not adopt the newer deletion epoch.
func TestRecoveredHourCannotAdoptDeletionAfterEvidenceRead(t *testing.T) {
	for _, mode := range []string{"single", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			source, err := capture.SanitizeObservation("editor.app", "", "Synthetic recovered evidence.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			hour, err := s.CaptureHourEvidence(ctx, start)
			if err != nil || len(hour.Evidence) != 1 {
				t.Fatal("recovered evidence", len(hour.Evidence), err)
			}
			id := "hour:" + start.Format("20060102T15Z")
			switch mode {
			case "single":
				err = s.DeleteChronicle(ctx, id)
			case "all":
				err = s.DeleteAllChronicles(ctx)
			case "unrelated":
				err = s.DeleteChronicle(ctx, "hour:"+start.Add(time.Hour).Format("20060102T15Z"))
			}
			if err != nil {
				t.Fatal(err)
			}
			g := &deletingHourGenerator{erase: func() error { return nil }}
			w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			err = w.Process(ctx, hour)
			if mode == "unrelated" {
				if err != nil {
					t.Fatal("unrelated deletion rejected recovered work", err)
				}
				if _, found, err := s.GetChronicle(ctx, id); err != nil || !found {
					t.Fatal("valid recap missing", found, err)
				}
			} else {
				if !errors.Is(err, chronicle.ErrGenerationSuperseded) {
					t.Fatalf("pre-erasure evidence was accepted: %v", err)
				}
				if _, found, err := s.GetChronicle(ctx, id); err != nil || found {
					t.Fatal("deleted recap was recreated", found, err)
				}
			}
		})
	}
}

type acquiredEvidenceGenerator struct{ calls atomic.Int32 }

func (*acquiredEvidenceGenerator) CountInputTokens(context.Context, chronicle.Packed) (int, error) {
	return 10, nil
}
func (g *acquiredEvidenceGenerator) Generate(_ context.Context, p chronicle.Packed, _ int) (chronicle.Summary, error) {
	g.calls.Add(1)
	return chronicle.Summary{HourID: p.HourID, Start: p.Start, End: p.End, Text: "A recovered hour.", SourceIDs: p.SourceIDs}, nil
}

type nonFencingSummaryRepository struct{ store *durable.Store }

func (r nonFencingSummaryRepository) GetChronicle(ctx context.Context, id string) (chronicle.Summary, bool, error) {
	return r.store.GetChronicle(ctx, id)
}

func TestQueuedRecoveredHourIsRejectedBeforeInference(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("editor.app", "", "Synthetic queued recovery.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	id := "hour:" + start.Format("20060102T15Z")
	if err = s.DeleteChronicle(ctx, id); err != nil {
		t.Fatal(err)
	}
	g := &acquiredEvidenceGenerator{}
	w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err = w.Schedule(ctx, hour); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		status := w.Status()
		if status.Queued == 0 && status.Running == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue did not drain")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if calls := g.calls.Load(); calls != 0 {
		t.Fatalf("superseded evidence reached inference %d times", calls)
	}
	if _, found, err := s.GetChronicle(ctx, id); err != nil || found {
		t.Fatal("stale recap published", found, err)
	}
}

func TestRecoveredHourRequiresItsOwnFenceAndCompatibleRepository(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	source, _ := capture.SanitizeObservation("editor.app", "", "Synthetic bound evidence.", 1024)
	if err = s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if hour.Generation == nil {
		t.Fatal("recovery did not bind erasure state")
	}
	wrong := *hour.Generation
	wrong.HourID = "hour:20261106T11Z"
	hour.Generation = &wrong
	g := &acquiredEvidenceGenerator{}
	w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	if err = w.Process(ctx, hour); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("wrong-hour receipt was admitted", err)
	}
	w.Close()
	hour.Generation.HourID = "hour:20261106T10Z"
	w = chronicle.NewWorker(nonFencingSummaryRepository{s}, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err = w.Process(ctx, hour); !errors.Is(err, chronicle.ErrWorkerUnavailable) {
		t.Fatal("unfenced repository admitted bound evidence", err)
	}
	if g.calls.Load() != 0 {
		t.Fatal("invalid receipt reached inference")
	}
}

func TestRecoveredHourCannotUseAnotherEncryptedStoreFence(t *testing.T) {
	ctx := context.Background()
	key := securestore.OfflineFixtureKey()
	a, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "a.db"), key, durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(a.Close)
	b, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "b.db"), key, durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(b.Close)
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("editor.app", "", "Synthetic shared evidence.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*durable.Store{a, b} {
		if err = s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	hour, err := a.CaptureHourEvidence(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	g := &acquiredEvidenceGenerator{}
	w := chronicle.NewWorker(b, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err = w.Process(ctx, hour); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatal("another store accepted the evidence fence", err)
	}
	if g.calls.Load() != 0 {
		t.Fatal("foreign evidence reached inference")
	}
	if _, found, err := b.GetChronicle(ctx, "hour:20261106T10Z"); err != nil || found {
		t.Fatal("foreign recap published", found, err)
	}
}

func TestRecoveredHourFenceSurvivesReopeningSameStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(testdir.Private(t), "memory.db")
	key := securestore.OfflineFixtureKey()
	s, err := durable.OpenDurable(path, key, durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	source, _ := capture.SanitizeObservation("editor.app", "", "Synthetic reopened recovery.", 1024)
	if err = s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = durable.OpenDurable(path, key, durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	g := &acquiredEvidenceGenerator{}
	w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err = w.Process(ctx, hour); err != nil {
		t.Fatal("same-store receipt rejected after reopen", err)
	}
	if g.calls.Load() != 1 {
		t.Fatal("same-store recovery did not reach inference")
	}
	if _, found, err := s.GetChronicle(ctx, "hour:20261106T10Z"); err != nil || !found {
		t.Fatal("recap not stored", found, err)
	}
}
