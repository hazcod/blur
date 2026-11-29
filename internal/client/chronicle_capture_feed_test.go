package client

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/power"
)

type captureFeedFixture struct {
	mu        sync.Mutex
	pending   bool
	sources   []capture.Evidence
	reads     int
	entered   chan struct{}
	release   chan struct{}
	hourReads int
	hour      chronicle.Hour
}

type blockedHourFeedReader struct {
	*captureFeedFixture
	entered, release chan struct{}
	err              error
}

func (r *blockedHourFeedReader) CaptureHourEvidence(ctx context.Context, start time.Time) (chronicle.Hour, error) {
	close(r.entered)
	select {
	case <-r.release:
	case <-ctx.Done():
		return chronicle.Hour{}, ctx.Err()
	}
	if r.err != nil {
		return chronicle.Hour{}, r.err
	}
	return r.captureFeedFixture.CaptureHourEvidence(ctx, start)
}

func TestChronicleCaptureRecoveryFencesOnlyPreviouslyQueuedSameHourJobs(t *testing.T) {
	for _, mode := range []string{"fenced", "empty", "missing", "read-error", "purged"} {
		t.Run(mode, func(t *testing.T) {
			start := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
			receipt := chronicle.GenerationReceipt{HourID: "hour:" + start.Format("20060102T15Z"), Global: 2}
			prior := chronicle.GenerationReceipt{HourID: receipt.HourID, Global: 1}
			hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{workerEvidence(start)}, Generation: &receipt}
			if mode == "empty" {
				hour.Evidence = nil
			}
			if mode == "missing" {
				hour.Generation = nil
			}
			r := &blockedHourFeedReader{captureFeedFixture: &captureFeedFixture{hour: hour}, entered: make(chan struct{}), release: make(chan struct{})}
			if mode == "read-error" {
				r.err = errors.New("synthetic read failure")
			}
			w := newTestWorker()
			defer w.Close()
			f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, captureWake: make(chan struct{}, 1)}
			head := chronicleCaptureJob{edition: "head", at: start.Add(time.Minute), reader: r}
			f.captures = []chronicleCaptureJob{
				head,
				{edition: "sibling", at: start.Add(2 * time.Minute)},
				{edition: "other-hour", at: start.Add(time.Hour)},
				{edition: "already-bound", at: start.Add(3 * time.Minute), retrying: true, retryGeneration: &prior},
			}
			done := make(chan struct{})
			go func() { f.recoverCaptureHour(context.Background(), head, 1); close(done) }()
			select {
			case <-r.entered:
			case <-time.After(time.Second):
				close(r.release)
				t.Fatal("hour read did not start")
			}
			f.mu.Lock()
			f.captures = append(f.captures, chronicleCaptureJob{edition: "later", at: start.Add(4 * time.Minute)})
			f.mu.Unlock()
			if mode == "purged" {
				f.Purge()
			}
			close(r.release)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("hour recovery did not finish")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if mode == "purged" {
				if len(f.captures) != 0 {
					t.Fatal("purged queue was restored")
				}
				return
			}
			if len(f.captures) != 4 {
				t.Fatalf("remaining jobs = %d, want 4", len(f.captures))
			}
			sibling, other, bound, later := f.captures[0], f.captures[1], f.captures[2], f.captures[3]
			if mode == "fenced" || mode == "empty" {
				if !sibling.retrying || sibling.retryGeneration == nil || *sibling.retryGeneration != receipt || sibling.retryGeneration == &receipt {
					t.Fatal("previously queued sibling did not retain a copied receipt")
				}
			} else if sibling.retrying || sibling.retryGeneration != nil {
				t.Fatal("unavailable receipt was assigned to sibling")
			}
			if other.retrying || later.retrying || !bound.retrying || bound.retryGeneration == nil || *bound.retryGeneration != prior {
				t.Fatal("recovery changed an unrelated, later, or already-bound job")
			}
		})
	}
}

func TestChronicleCaptureBoundRecoverySurvivesClockMovingBackward(t *testing.T) {
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	receipt := chronicle.GenerationReceipt{HourID: "hour:" + start.Format("20060102T15Z")}
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{workerEvidence(start)}, Generation: &receipt}
	r := &captureFeedFixture{hour: hour}
	w := newTestWorker()
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, captureWake: make(chan struct{}, 1)}
	f.captures = []chronicleCaptureJob{{edition: "bound", at: start.Add(time.Minute), reader: r, retrying: true, retryGeneration: &receipt}}
	f.processCapture()
	r.mu.Lock()
	reads := r.hourReads
	r.mu.Unlock()
	if reads != 1 {
		t.Fatal("bound closed-hour job bypassed its recovery fence after clock change")
	}
}

func (r *captureFeedFixture) CaptureIndexPending(context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pending, nil
}
func (r *captureFeedFixture) ListCaptureSourceIDs(_ context.Context, _ string, after int64, limit int) ([]string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit != 1 {
		panic("unbounded fixture metadata request")
	}
	index := int(after + 1)
	if index >= len(r.sources) {
		return nil, false, nil
	}
	return []string{r.sources[index].SourceID()}, index+1 < len(r.sources), nil
}
func (r *captureFeedFixture) GetSourceEvidenceWithCaptureTime(_ context.Context, id string) (capture.Evidence, time.Time, bool, error) {
	r.mu.Lock()
	r.reads++
	entered, release := r.entered, r.release
	r.entered = nil
	var source capture.Evidence
	for _, e := range r.sources {
		if e.SourceID() == id {
			source = e
			break
		}
	}
	r.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if release != nil {
		<-release
	} // deliberately cancellation-ignoring synthetic port
	return source, time.Unix(1, 0).UTC(), source.Validate() == nil, nil
}
func (r *captureFeedFixture) CaptureHourEvidence(context.Context, time.Time) (chronicle.Hour, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hourReads++
	return r.hour, nil
}

func makeCaptureFeedSource(t *testing.T, at time.Time) (capture.CaptureSummary, []capture.Evidence) {
	t.Helper()
	b, err := capture.NewCaptureBuilder("editor.app", "example.test", strings.Repeat("c", 64), at)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Abort()
	var parts []capture.CapturePart
	emit := func(_ context.Context, p []capture.CapturePart) error { parts = append(parts, p...); return nil }
	if err = b.Write(context.Background(), strings.Repeat("Ordered compiler evidence. ", 2000)+"Mira owns rollback.", emit); err != nil {
		t.Fatal(err)
	}
	summary, err := b.Finish(context.Background(), capture.CaptureComplete, emit)
	if err != nil {
		t.Fatal(err)
	}
	var sources []capture.Evidence
	for _, part := range parts {
		e, err := capture.CapturePartEvidence(summary, part, strings.Repeat("e", 64))
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, e)
	}
	return summary, sources
}
func waitCaptureFeed(t *testing.T, f *chronicleFeed, count int) chronicle.Hour {
	t.Helper()
	deadline := time.After(2 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if h, ok := f.CurrentHour(); ok && len(h.Evidence) == count {
			return h
		}
		select {
		case <-deadline:
			t.Fatal("capture feed did not resolve bounded metadata")
			return chronicle.Hour{}
		case <-tick.C:
		}
	}
}

func TestChronicleCaptureFeedWaitsForIndexThenRetainsBoundedActualVisitEvidence(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	r := &captureFeedFixture{pending: true, sources: sources}
	f := newChronicleFeed()
	defer f.Close()
	w := newTestWorker()
	defer w.Close()
	f.SetWorker(w)
	f.AddCapture(summary, true, r)
	// Barrier on the same worker: a pending index cannot load payloads.
	time.Sleep(10 * time.Millisecond)
	r.mu.Lock()
	if r.reads != 0 {
		t.Fatal("pending index read capture payload")
	}
	r.pending = false
	r.mu.Unlock()
	f.WakeCaptures()
	h := waitCaptureFeed(t, f, len(sources))
	for _, e := range h.Evidence {
		if !e.At.Equal(at) || len(e.Text()) > chronicle.MaxEvidenceItemBytes || !e.Excerpted() {
			t.Fatal("feed retained full source or invented saved/index time")
		}
	}
}

func TestChronicleCaptureFeedPurgeRejectsCancellationIgnoringReadWithoutClearingNewHour(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	entered, release := make(chan struct{}), make(chan struct{})
	r := &captureFeedFixture{sources: sources, entered: entered, release: release}
	f := newChronicleFeed()
	defer f.Close()
	w := newTestWorker()
	defer w.Close()
	f.SetWorker(w)
	f.AddCapture(summary, true, r)
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("source read not entered")
	}
	f.Purge()
	o, _ := capture.SanitizeObservation("editor.app", "", "new epoch evidence", 512)
	f.Add(o, at)
	close(release)
	h := waitCaptureFeed(t, f, 1)
	if h.Evidence[0].SourceID() != o.ContentID() {
		t.Fatal("old capture survived deletion epoch")
	}
}

func TestChronicleCaptureFeedCloseJoinsActualReadAndMetadataAdmissionIsBounded(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	entered, release := make(chan struct{}), make(chan struct{})
	r := &captureFeedFixture{sources: sources, entered: entered, release: release}
	f := newChronicleFeed()
	w := newTestWorker()
	defer w.Close()
	f.SetWorker(w)
	f.AddCapture(summary, true, r)
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		f.Close()
		t.Fatal("source read not entered")
	}
	closed := make(chan struct{})
	go func() { f.Close(); close(closed) }()
	select {
	case <-closed:
		close(release)
		t.Fatal("Close abandoned active source read")
	case <-time.After(10 * time.Millisecond):
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close did not join released read")
	}
	f.AddCapture(summary, true, r)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.captures) != 0 || f.current != nil {
		t.Fatal("closed feed retained capture metadata")
	}
}

type captureFeedBlockingModel struct {
	entered, release chan struct{}
	once             sync.Once
}

func (m *captureFeedBlockingModel) CountInputTokens(context.Context, chronicle.Packed) (int, error) {
	return 12, nil
}
func (m *captureFeedBlockingModel) Generate(ctx context.Context, p chronicle.Packed, _ int) (chronicle.Summary, error) {
	first := false
	m.once.Do(func() { first = true; close(m.entered) })
	if first {
		select {
		case <-ctx.Done():
			return chronicle.Summary{}, ctx.Err()
		case <-m.release:
		}
	}
	return chronicle.Summary{HourID: p.HourID, Start: p.Start, End: p.End, Text: "A short recap.", SourceIDs: p.SourceIDs}, nil
}

func TestChronicleCaptureFeedRetainsLateIndexedHourWhileEarlierGenerationRuns(t *testing.T) {
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	hour := chronicle.Hour{Start: at.Truncate(time.Hour), End: at.Truncate(time.Hour).Add(time.Hour)}
	hour.Generation = &chronicle.GenerationReceipt{HourID: "hour:" + hour.Start.Format("20060102T15Z")}
	for _, s := range sources {
		e, err := chronicle.NewSourceEvidence(s, at, 9)
		if err != nil {
			t.Fatal(err)
		}
		hour.Evidence = append(hour.Evidence, e)
	}
	// The real worker requires chronological source ordering for equal times.
	sort.Slice(hour.Evidence, func(i, j int) bool { return hour.Evidence[i].SourceID() < hour.Evidence[j].SourceID() })
	repo := &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 8)}
	model := &captureFeedBlockingModel{entered: make(chan struct{}), release: make(chan struct{})}
	w := chronicle.NewWorker(repo, feedPolicy{}, model, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	old := hour
	old.Evidence = old.Evidence[:1]
	if err := w.Schedule(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	select {
	case <-model.entered:
	case <-time.After(time.Second):
		close(model.release)
		t.Fatal("old generation not active")
	}
	r := &captureFeedFixture{sources: sources, hour: hour}
	f := newChronicleFeed()
	defer f.Close()
	f.SetWorker(w)
	f.AddCapture(summary, true, r)
	deadline := time.After(time.Second)
	for {
		r.mu.Lock()
		reads := r.hourReads
		r.mu.Unlock()
		if reads > 0 {
			break
		}
		select {
		case <-deadline:
			close(model.release)
			t.Fatal("expired capture not resolved")
		case <-time.After(time.Millisecond):
		}
	}
	f.mu.Lock()
	retained := len(f.captures)
	f.mu.Unlock()
	if retained != 1 {
		close(model.release)
		t.Fatal("duplicate active hour dropped the pending full input")
	}
	close(model.release)
	deadline = time.After(2 * time.Second)
	for {
		row, found, err := repo.GetChronicle(context.Background(), "hour:"+hour.Start.Format("20060102T15Z"))
		if err == nil && found && len(row.SourceIDs) == len(hour.Evidence) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("late indexed parts never replaced earlier recap")
		case <-repo.notify:
		}
	}
}

func TestChronicleCaptureFeedDoesNotRetryUnfencedHour(t *testing.T) {
	start := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{workerEvidence(start)}}
	repo := &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 4)}
	model := &captureFeedBlockingModel{entered: make(chan struct{}), release: make(chan struct{})}
	w := chronicle.NewWorker(repo, feedPolicy{}, model, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	defer close(model.release)
	if err := w.Schedule(context.Background(), hour); err != nil {
		t.Fatal(err)
	}
	select {
	case <-model.entered:
	case <-time.After(time.Second):
		t.Fatal("first generation did not start")
	}
	r := &captureFeedFixture{hour: hour}
	f := newChronicleFeed()
	defer f.Close()
	f.SetWorker(w)
	job := chronicleCaptureJob{at: start.Add(time.Minute), reader: r}
	f.mu.Lock()
	f.captures = append(f.captures, job)
	generation := f.generation
	f.mu.Unlock()
	f.recoverCaptureHour(context.Background(), job, generation)
	f.mu.Lock()
	remaining := len(f.captures)
	limited := !f.limitedStart.IsZero()
	f.mu.Unlock()
	if remaining != 0 || !limited {
		t.Fatal("unfenced busy hour was retained for retry")
	}
}

func TestChronicleCaptureMetadataOverflowMarksCoverageWithoutPayloadQueue(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour)
	summary, sources := makeCaptureFeedSource(t, at)
	w := newTestWorker()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &chronicleFeed{worker: w, ctx: ctx, captureWake: make(chan struct{}, 1), generation: 1}
	for i := 0; i < maxChronicleFeedQueue; i++ {
		f.captures = append(f.captures, chronicleCaptureJob{edition: summary.ContentID(), at: at.Add(time.Duration(i+1) * time.Second), after: -1})
	}
	f.AddCapture(summary, true, &captureFeedFixture{sources: sources})
	if len(f.captures) != maxChronicleFeedQueue || f.limitedStart.IsZero() {
		t.Fatal("capture metadata overflow unbounded or coverage not marked")
	}
}

type changingHourFeedReader struct {
	*captureFeedFixture
	hours  []chronicle.Hour
	errors []error
}

func (r *changingHourFeedReader) CaptureHourEvidence(context.Context, time.Time) (chronicle.Hour, error) {
	h, err := r.hours[0], r.errors[0]
	r.hours, r.errors = r.hours[1:], r.errors[1:]
	return h, err
}

func TestChronicleCaptureRecoveryRetriesChangedEvidenceWithOriginalFence(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprint(deleted), func(t *testing.T) {
			start := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
			original := chronicle.GenerationReceipt{HourID: "hour:" + start.Format("20060102T15Z"), Global: 1}
			later := original
			if deleted {
				later.Global++
			}
			partial := chronicle.Hour{Start: start, End: start.Add(time.Hour), Generation: &original}
			complete := chronicle.Hour{Start: start, End: start.Add(time.Hour), Generation: &later}
			r := &changingHourFeedReader{captureFeedFixture: &captureFeedFixture{}, hours: []chronicle.Hour{partial, complete}, errors: []error{chronicle.ErrEvidenceChanged, nil}}
			f := &chronicleFeed{ctx: context.Background(), generation: 1, captureWake: make(chan struct{}, 1)}
			job := chronicleCaptureJob{edition: "head", at: start.Add(time.Minute), reader: r}
			f.captures = []chronicleCaptureJob{job, {edition: "sibling", at: start.Add(2 * time.Minute)}}
			f.recoverCaptureHour(context.Background(), job, 1)
			if len(f.captures) != 2 || !f.captures[1].retrying || !sameChronicleGeneration(f.captures[1].retryGeneration, &original) || !sameChronicleGeneration(f.captures[0].retryGeneration, &original) {
				t.Fatalf("retry lost initial fence: %+v", f.captures)
			}
			f.captures[0], f.captures[1] = f.captures[1], f.captures[0]
			f.recoverCaptureHour(context.Background(), f.captures[0], 1)
			if len(f.captures) != 1 {
				t.Fatalf("head not finished: %+v", f.captures)
			}
			if deleted && f.limitedStart.IsZero() {
				t.Fatal("superseded recovery not marked limited")
			}
		})
	}
}

func TestChronicleCaptureRecoveryRotatesAndRejectsDeletedQueuedJobs(t *testing.T) {
	start := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Hour)
	original := chronicle.GenerationReceipt{HourID: "hour:" + start.Format("20060102T15Z"), Global: 1}
	later := original
	later.Global++
	partial := chronicle.Hour{Start: start, End: start.Add(time.Hour), Generation: &original}
	deletedHour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Generation: &later, Evidence: []chronicle.Evidence{workerEvidence(start)}}
	r := &changingHourFeedReader{captureFeedFixture: &captureFeedFixture{}, hours: []chronicle.Hour{partial, deletedHour, deletedHour}, errors: []error{chronicle.ErrEvidenceChanged, nil, nil}}
	otherStart := start.Add(time.Hour)
	otherReceipt := chronicle.GenerationReceipt{HourID: "hour:" + otherStart.Format("20060102T15Z")}
	other := &captureFeedFixture{hour: chronicle.Hour{Start: otherStart, End: otherStart.Add(time.Hour), Generation: &otherReceipt, Evidence: []chronicle.Evidence{workerEvidence(otherStart)}}}
	repo := &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 1)}
	worker := chronicle.NewWorker(repo, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer worker.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: worker, generation: 1, captureWake: make(chan struct{}, 1)}
	f.captures = []chronicleCaptureJob{{edition: "head", at: start.Add(time.Minute), reader: r}, {edition: "sibling", at: start.Add(2 * time.Minute), reader: r}, {edition: "other", at: otherStart.Add(time.Minute), reader: other}}
	for i, want := range []string{"head", "sibling", "other", "head"} {
		if len(f.captures) == 0 || f.captures[0].edition != want {
			t.Fatalf("step %d queue = %+v", i, f.captures)
		}
		f.recoverCaptureHour(context.Background(), f.captures[0], 1)
	}
	select {
	case <-repo.notify:
	case <-time.After(3 * time.Second):
		t.Fatal("unrelated hour did not progress")
	}
	if _, found, _ := repo.GetChronicle(context.Background(), original.HourID); found {
		t.Fatal("deleted hour was scheduled")
	}
	if _, found, _ := repo.GetChronicle(context.Background(), otherReceipt.HourID); !found {
		t.Fatal("unrelated hour missing")
	}
	if len(f.captures) != 0 {
		t.Fatalf("jobs left queued: %+v", f.captures)
	}
}

func TestChronicleCaptureAcquiredPreservesVisitFenceInLiveHour(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	origin := chronicle.AcquisitionReceipt{Generation: chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z"), Hour: 1}, ExplicitHour: 1, NotBefore: at.Add(-time.Second)}
	reader := &captureFeedFixture{sources: sources}
	w := newTestWorker()
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, captureWake: make(chan struct{}, 1)}
	defer f.Purge()
	f.AddCaptureAcquired(summary, &origin, sources[0].SourceID(), reader)
	f.processCapture()
	hour, ok := f.CurrentHour()
	if !ok || hour.Generation == nil || *hour.Generation != origin.Generation || len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != sources[0].SourceID() {
		t.Fatalf("acquired capture lost fence: %+v", hour)
	}
}

func TestChronicleCaptureAcquiredClosedRecoveryCannotAdoptNewerFence(t *testing.T) {
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	old := chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z"), Hour: 1}
	newer := old
	newer.Hour++
	origin := chronicle.AcquisitionReceipt{Generation: old, ExplicitHour: 1, NotBefore: at.Add(-time.Second)}
	reader := &captureFeedFixture{sources: sources, hour: chronicle.Hour{Start: at.Truncate(time.Hour), End: at.Truncate(time.Hour).Add(time.Hour), Generation: &newer, Evidence: []chronicle.Evidence{workerEvidence(at.Truncate(time.Hour))}}}
	repo := &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 1)}
	w := chronicle.NewWorker(repo, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, captureWake: make(chan struct{}, 1)}
	defer f.Purge()
	f.AddCaptureAcquired(summary, &origin, sources[0].SourceID(), reader)
	f.processCapture()
	if len(f.captures) != 0 || f.limitedStart.IsZero() {
		t.Fatalf("stale acquired job survived: %+v", f.captures)
	}
	if _, found, _ := repo.GetChronicle(context.Background(), old.HourID); found {
		t.Fatal("stale capture was scheduled")
	}
}

func (r *captureFeedFixture) ListCaptureSourceIDsForPublication(ctx context.Context, id, firstSource string, after int64, limit int) ([]string, bool, error) {
	if len(r.sources) > 0 && r.sources[0].SourceID() != firstSource {
		return nil, false, errors.New("publication changed")
	}
	return r.ListCaptureSourceIDs(ctx, id, after, limit)
}

func TestChronicleCaptureQueueKeepsDistinctVisitsAtSameClockTime(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	first, sources := makeCaptureFeedSource(t, at)
	second, _ := makeCaptureFeedSource(t, at)
	if first.ContentID() != second.ContentID() || first.Header().CaptureID() == second.Header().CaptureID() {
		t.Fatal("fixture does not represent distinct identical visits")
	}
	old := chronicle.AcquisitionReceipt{Generation: chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z"), Hour: 1}, ExplicitHour: 1, NotBefore: at.Add(-time.Second)}
	newer := old
	newer.Generation.Hour++
	newer.ExplicitHour++
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			reader := &captureFeedFixture{sources: sources}
			w := newTestWorker()
			defer w.Close()
			f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, captureWake: make(chan struct{}, 1)}
			defer f.Purge()
			if reverse {
				f.AddCaptureAcquired(second, &newer, sources[0].SourceID(), reader)
				f.AddCaptureAcquired(first, &old, sources[0].SourceID(), reader)
			} else {
				f.AddCaptureAcquired(first, &old, sources[0].SourceID(), reader)
				f.AddCaptureAcquired(second, &newer, sources[0].SourceID(), reader)
			}
			if len(f.captures) != 2 {
				t.Fatalf("distinct same-time visits coalesced: %+v", f.captures)
			}
		})
	}
}

type replacingAcquiredFeedReader struct {
	*captureFeedFixture
	entered, release chan struct{}
	replaced         atomic.Bool
}

func (r *replacingAcquiredFeedReader) CaptureHourEvidence(ctx context.Context, start time.Time) (chronicle.Hour, error) {
	hour, err := r.captureFeedFixture.CaptureHourEvidence(ctx, start)
	close(r.entered)
	select {
	case <-r.release:
		return hour, err
	case <-ctx.Done():
		return chronicle.Hour{}, ctx.Err()
	}
}
func (r *replacingAcquiredFeedReader) ListCaptureSourceIDsForPublication(ctx context.Context, id, first string, after int64, limit int) ([]string, bool, error) {
	if r.replaced.Load() {
		return nil, false, errors.New("publication replaced")
	}
	return r.captureFeedFixture.ListCaptureSourceIDsForPublication(ctx, id, first, after, limit)
}
func TestChronicleCaptureClosedRecoveryRejectsReplacementDuringScan(t *testing.T) {
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	summary, sources := makeCaptureFeedSource(t, at)
	receipt := chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z"), Hour: 1}
	origin := chronicle.AcquisitionReceipt{Generation: receipt, ExplicitHour: 1, NotBefore: at.Add(-time.Second)}
	reader := &replacingAcquiredFeedReader{captureFeedFixture: &captureFeedFixture{sources: sources, hour: chronicle.Hour{Start: at.Truncate(time.Hour), End: at.Truncate(time.Hour).Add(time.Hour), Generation: &receipt, Evidence: []chronicle.Evidence{workerEvidence(at.Truncate(time.Hour))}}}, entered: make(chan struct{}), release: make(chan struct{})}
	repo := &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 1)}
	w := chronicle.NewWorker(repo, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, captureWake: make(chan struct{}, 1)}
	defer f.Purge()
	f.AddCaptureAcquired(summary, &origin, sources[0].SourceID(), reader)
	done := make(chan struct{})
	go func() { f.processCapture(); close(done) }()
	select {
	case <-reader.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not start")
	}
	reader.replaced.Store(true)
	close(reader.release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not finish")
	}
	if len(f.captures) != 0 || f.limitedStart.IsZero() {
		t.Fatalf("replaced job survived: %+v", f.captures)
	}
	if _, found, _ := repo.GetChronicle(context.Background(), receipt.HourID); found {
		t.Fatal("replaced publication scheduled")
	}
}
