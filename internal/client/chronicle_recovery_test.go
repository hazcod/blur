package client

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/power"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type recoveryReader struct {
	calls        []time.Time
	withEvidence bool
}

func (r *recoveryReader) CaptureHourEvidence(_ context.Context, start time.Time) (chronicle.Hour, error) {
	r.calls = append(r.calls, start)
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour)}
	if r.withEvidence {
		hour.Evidence = []chronicle.Evidence{workerEvidence(start)}
	}
	return hour, nil
}

type recoveryScheduler struct {
	enabled bool
	hours   []chronicle.Hour
}

func workerEvidence(at time.Time) chronicle.Evidence {
	o, _ := capture.SanitizeObservation("editor.app", "", "recovery fixture", 1024)
	return chronicle.Evidence{Observation: o, At: at.Add(time.Minute), Salience: 1}
}
func (s *recoveryScheduler) BackgroundSummariesEnabled() bool { return s.enabled }
func (s *recoveryScheduler) ScheduleClosedHour(_ context.Context, h chronicle.Hour) error {
	s.hours = append(s.hours, h)
	return nil
}

func TestChronicleRecoveryIsConsentGatedAndReadsOnlyPrevious24ClosedHours(t *testing.T) {
	now := time.Date(2026, 11, 6, 14, 34, 0, 0, time.UTC)
	reader := &recoveryReader{withEvidence: true}
	scheduler := &recoveryScheduler{}
	if err := recoverClosedChronicles(context.Background(), now, reader, scheduler); err != nil {
		t.Fatal(err)
	}
	if len(reader.calls) != 0 {
		t.Fatal("read capture history while background summaries were disabled")
	}
	scheduler.enabled = true
	if err := recoverClosedChronicles(context.Background(), now, reader, scheduler); err != nil {
		t.Fatal(err)
	}
	if len(reader.calls) != maxChronicleRecoveryHours || len(scheduler.hours) != maxChronicleRecoveryHours {
		t.Fatalf("recovery scanned %d/scheduled %d, want %d", len(reader.calls), len(scheduler.hours), maxChronicleRecoveryHours)
	}
	if !reader.calls[0].Equal(now.Truncate(time.Hour).Add(-24*time.Hour)) || !reader.calls[len(reader.calls)-1].Equal(now.Truncate(time.Hour).Add(-time.Hour)) {
		t.Fatalf("recovery hours not closed and chronological: %v .. %v", reader.calls[0], reader.calls[len(reader.calls)-1])
	}
}

type erasingRecoveryReader struct {
	store *durable.Store
	erase func(context.Context, time.Time) error
}

func (r erasingRecoveryReader) CaptureHourEvidence(ctx context.Context, start time.Time) (chronicle.Hour, error) {
	hour, err := r.store.CaptureHourEvidence(ctx, start)
	if err == nil && len(hour.Evidence) > 0 {
		err = r.erase(ctx, start)
	}
	return hour, err
}

type processingRecoveryScheduler struct{ worker *chronicle.Worker }

func (processingRecoveryScheduler) BackgroundSummariesEnabled() bool { return true }
func (s processingRecoveryScheduler) ScheduleClosedHour(ctx context.Context, h chronicle.Hour) error {
	return s.worker.Process(ctx, h)
}

type recoveryEvidenceModel struct{ calls atomic.Int32 }

func (*recoveryEvidenceModel) CountInputTokens(context.Context, chronicle.Packed) (int, error) {
	return 12, nil
}
func (g *recoveryEvidenceModel) Generate(_ context.Context, p chronicle.Packed, _ int) (chronicle.Summary, error) {
	g.calls.Add(1)
	return chronicle.Summary{HourID: p.HourID, Start: p.Start, End: p.End, Text: "A recovered synthetic recap.", SourceIDs: p.SourceIDs}, nil
}

func TestClosedHourRecoveryCannotRepublishEvidenceReadBeforeDeletion(t *testing.T) {
	for _, mode := range []string{"single", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			source, err := capture.SanitizeObservation("editor.app", "", "Synthetic recovery evidence.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			id := "hour:" + start.Format("20060102T15Z")
			row := chronicle.Summary{HourID: id, Start: start, End: start.Add(time.Hour), Text: "Original synthetic recap.", SourceIDs: []string{source.ContentID()}}
			if err = putTestChronicle(s, ctx, row); err != nil {
				t.Fatal(err)
			}
			g := &recoveryEvidenceModel{}
			w := chronicle.NewWorker(s, feedPolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			reader := erasingRecoveryReader{store: s, erase: func(ctx context.Context, start time.Time) error {
				switch mode {
				case "single":
					return s.DeleteChronicle(ctx, id)
				case "all":
					return s.DeleteAllChronicles(ctx)
				default:
					return s.DeleteChronicle(ctx, "hour:"+start.Add(time.Hour).Format("20060102T15Z"))
				}
			}}
			if err = recoverClosedChronicles(ctx, start.Add(2*time.Hour), reader, processingRecoveryScheduler{w}); err != nil {
				t.Fatal(err)
			}
			_, found, err := s.GetChronicle(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated" {
				if !found || g.calls.Load() != 1 {
					t.Fatal("unrelated deletion prevented valid recovery", found, g.calls.Load())
				}
			} else if found || g.calls.Load() != 0 {
				t.Fatal("recovery revived erased recap", found, g.calls.Load())
			}
			if _, found, err = s.GetObservation(ctx, source.ContentID()); err != nil || !found {
				t.Fatal("source evidence was lost", found, err)
			}
		})
	}
}

type erasingCaptureFeedReader struct {
	*durable.Store
	erase func(context.Context, time.Time) error
}

type gatedRetryCaptureReader struct {
	*durable.Store
	reads          atomic.Int32
	entered        chan struct{}
	release        chan struct{}
	pendingEntered chan struct{}
	pendingRelease chan struct{}
	pendingGated   atomic.Bool
}

func (r *gatedRetryCaptureReader) CaptureIndexPending(ctx context.Context) (bool, error) {
	if r.pendingEntered != nil && r.pendingGated.CompareAndSwap(false, true) {
		close(r.pendingEntered)
		select {
		case <-r.pendingRelease:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return r.Store.CaptureIndexPending(ctx)
}

func (r *gatedRetryCaptureReader) CaptureHourEvidence(ctx context.Context, start time.Time) (chronicle.Hour, error) {
	if r.reads.Add(1) == 2 {
		close(r.entered)
		select {
		case <-r.release:
		case <-ctx.Done():
			return chronicle.Hour{}, ctx.Err()
		}
	}
	return r.Store.CaptureHourEvidence(ctx, start)
}

func TestLateCaptureBusyRetryCannotAdoptDeletionEpoch(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		siblings   bool
	}{
		{"single", "single", false}, {"all", "all", false}, {"unrelated", "unrelated", false},
		{"queued-siblings-single", "single", true}, {"queued-siblings-all", "all", true}, {"queued-siblings-unrelated", "unrelated", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			start := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
			a, _ := capture.SanitizeObservation("editor.app", "", "Synthetic first evidence.", 1024)
			b, _ := capture.SanitizeObservation("editor.app", "", "Synthetic later evidence.", 1024)
			if err := s.PutObservationAt(ctx, a, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			initial, err := s.CaptureHourEvidence(ctx, start)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutObservationAt(ctx, b, start.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			id := "hour:" + start.Format("20060102T15Z")
			if err := putTestChronicle(s, ctx, chronicle.Summary{HourID: id, Start: start, End: start.Add(time.Hour), Text: "Original recap.", SourceIDs: []string{a.ContentID()}}); err != nil {
				t.Fatal(err)
			}
			model := &captureFeedBlockingModel{entered: make(chan struct{}), release: make(chan struct{})}
			w := chronicle.NewWorker(s, feedPolicy{}, model, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			if err := w.Schedule(ctx, initial); err != nil {
				t.Fatal(err)
			}
			select {
			case <-model.entered:
			case <-time.After(5 * time.Second):
				close(model.release)
				t.Fatal("first generation did not start")
			}
			r := &gatedRetryCaptureReader{Store: s, entered: make(chan struct{}), release: make(chan struct{})}
			if tc.siblings {
				r.pendingEntered, r.pendingRelease = make(chan struct{}), make(chan struct{})
			}
			f := newChronicleFeed()
			defer f.Close()
			f.SetWorker(w)
			summary, _ := makeCaptureFeedSource(t, start.Add(2*time.Minute))
			f.AddCapture(summary, true, r)
			if tc.siblings {
				select {
				case <-r.pendingEntered:
				case <-time.After(5 * time.Second):
					close(r.pendingRelease)
					close(r.release)
					close(model.release)
					t.Fatal("first capture index check did not start")
				}
				second, _ := makeCaptureFeedSource(t, start.Add(3*time.Minute))
				f.AddCapture(second, true, r)
				close(r.pendingRelease)
			}
			select {
			case <-r.entered:
			case <-time.After(5 * time.Second):
				close(r.release)
				close(model.release)
				t.Fatal("busy retry did not start")
			}
			switch tc.mode {
			case "single":
				err = s.DeleteChronicle(ctx, id)
			case "all":
				err = s.DeleteAllChronicles(ctx)
			default:
				err = s.DeleteChronicle(ctx, "hour:"+start.Add(time.Hour).Format("20060102T15Z"))
			}
			close(r.release)
			close(model.release)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(8 * time.Second)
			for {
				f.mu.Lock()
				pending := len(f.captures)
				f.mu.Unlock()
				status := w.Status()
				if pending == 0 && status.Queued == 0 && status.Running == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("retry did not finish")
				}
				time.Sleep(10 * time.Millisecond)
			}
			row, found, err := s.GetChronicle(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mode == "unrelated" {
				if !found || len(row.SourceIDs) != 2 {
					t.Fatal("unrelated deletion prevented refreshed recap", found, len(row.SourceIDs))
				}
			} else if found {
				t.Fatal("busy retry republished an erased recap")
			}
		})
	}
}

func (r *erasingCaptureFeedReader) CaptureHourEvidence(ctx context.Context, start time.Time) (chronicle.Hour, error) {
	hour, err := r.Store.CaptureHourEvidence(ctx, start)
	if err == nil && len(hour.Evidence) > 0 {
		err = r.erase(ctx, start)
	}
	return hour, err
}

func TestLateCaptureRecoveryCannotRepublishEvidenceReadBeforeDeletion(t *testing.T) {
	for _, mode := range []string{"single", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			source, err := capture.SanitizeObservation("editor.app", "", "Synthetic late capture.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.PutObservationAt(ctx, source, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			id := "hour:" + start.Format("20060102T15Z")
			row := chronicle.Summary{HourID: id, Start: start, End: start.Add(time.Hour), Text: "Original synthetic recap.", SourceIDs: []string{source.ContentID()}}
			if err = putTestChronicle(s, ctx, row); err != nil {
				t.Fatal(err)
			}
			g := &recoveryEvidenceModel{}
			w := chronicle.NewWorker(s, feedPolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			f := newChronicleFeed()
			defer f.Close()
			f.SetWorker(w)
			reader := &erasingCaptureFeedReader{Store: s, erase: func(ctx context.Context, start time.Time) error {
				switch mode {
				case "single":
					return s.DeleteChronicle(ctx, id)
				case "all":
					return s.DeleteAllChronicles(ctx)
				default:
					return s.DeleteChronicle(ctx, "hour:"+start.Add(time.Hour).Format("20060102T15Z"))
				}
			}}
			job := chronicleCaptureJob{at: start.Add(time.Minute), reader: reader}
			f.mu.Lock()
			f.captures = append(f.captures, job)
			generation := f.generation
			f.mu.Unlock()
			f.recoverCaptureHour(ctx, job, generation)
			deadline := time.Now().Add(5 * time.Second)
			for {
				status := w.Status()
				if status.Queued == 0 && status.Running == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("queued recovery did not finish")
				}
				time.Sleep(10 * time.Millisecond)
			}
			_, found, err := s.GetChronicle(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated" {
				if !found || g.calls.Load() != 1 {
					t.Fatal("unrelated deletion prevented valid recovery", found, g.calls.Load())
				}
			} else if found || g.calls.Load() != 0 {
				t.Fatal("late capture revived erased recap", found, g.calls.Load())
			}
		})
	}
}

type changingStartupReader struct {
	calls   int
	deleted bool
}

func (r *changingStartupReader) CaptureHourEvidence(_ context.Context, start time.Time) (chronicle.Hour, error) {
	r.calls++
	if r.calls > 2 {
		return chronicle.Hour{}, nil
	}
	receipt := chronicle.GenerationReceipt{HourID: "hour:" + start.Format("20060102T15Z"), Global: 1}
	if r.calls == 2 && r.deleted {
		receipt.Global++
	}
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Generation: &receipt, Evidence: []chronicle.Evidence{workerEvidence(start)}}
	if r.calls == 1 {
		return hour, chronicle.ErrEvidenceChanged
	}
	return hour, nil
}
func TestChronicleStartupRecoveryRetriesChangedEvidenceWithOriginalFence(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprint(deleted), func(t *testing.T) {
			r := &changingStartupReader{deleted: deleted}
			scheduler := &recoveryScheduler{enabled: true}
			if err := recoverClosedChronicles(context.Background(), time.Now(), r, scheduler); err != nil {
				t.Fatal(err)
			}
			want := 1
			if deleted {
				want = 0
			}
			if len(scheduler.hours) != want {
				t.Fatalf("scheduled %d hours, want %d", len(scheduler.hours), want)
			}
		})
	}
}
