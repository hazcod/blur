package client

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/power"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestAcquiredFeedKeepsPreReadFenceAcrossDeletionAndRevisit(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "An old queued synthetic page", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.PutObservationAtWithChronicleOrigin(ctx, o, at.Add(time.Second), receipt); err != nil || !ok {
		t.Fatalf("save: %v %v", ok, err)
	}
	w := chronicle.NewWorker(s, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	f := &chronicleFeed{ctx: ctx, worker: w, generation: 1, queue: make(chan capturedEvidence, 8)}
	defer f.Purge()
	f.AddAcquired(o, at.Add(time.Second), &receipt)
	if err := s.DeleteChronicle(ctx, receipt.Generation.HourID); err != nil {
		t.Fatal(err)
	}
	f.accept(<-f.queue)
	stale, ok := f.CurrentHour()
	if !ok || stale.Generation == nil || *stale.Generation != receipt.Generation {
		t.Fatal("queued visit adopted a later fence")
	}
	if err := w.Process(ctx, stale); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatalf("old visit reached recap: %v", err)
	}
	next, err := s.BeginChronicleAcquisition(ctx, at.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RecordObservationSightingWithChronicleOrigin(ctx, o, at.Add(3*time.Second), next); err != nil || !ok {
		t.Fatalf("revisit: %v %v", ok, err)
	}
	f.AddAcquired(o, at.Add(3*time.Second), &next)
	f.accept(<-f.queue)
	fresh, ok := f.CurrentHour()
	if !ok || fresh.Generation == nil || *fresh.Generation != next.Generation || len(fresh.Evidence) != 1 {
		t.Fatalf("fresh visit lost: %+v", fresh)
	}
	if err := w.Process(ctx, fresh); err != nil {
		t.Fatalf("fresh visit not admitted: %v", err)
	}
}

func TestUnverifiedQueuedVisitCannotAdoptKnownDeletion(t *testing.T) {
	for _, mode := range []string{"single", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
			o, _ := capture.SanitizeObservation("reader.app", "example.com", "An unverified queued synthetic source", 512)
			if err := s.PutObservationAt(ctx, o, at); err != nil {
				t.Fatal(err)
			}
			w := chronicle.NewWorker(s, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			f := &chronicleFeed{ctx: ctx, worker: w, generation: 1, queue: make(chan capturedEvidence, 8)}
			defer f.Purge()
			f.Add(o, at)
			switch mode {
			case "single":
				err = s.DeleteChronicle(ctx, "hour:"+at.Format("20060102T15Z"))
			case "all":
				err = s.DeleteAllChronicles(ctx)
			case "unrelated":
				err = s.DeleteChronicle(ctx, "hour:"+at.Add(time.Hour).Format("20060102T15Z"))
			}
			if err != nil {
				t.Fatal(err)
			}
			f.accept(<-f.queue)
			hour, ok := f.CurrentHour()
			if mode != "unrelated" {
				if ok || f.limitedStart.IsZero() {
					t.Fatalf("unverified evidence acquired a later fence: %+v", hour)
				}
				return
			}
			if !ok {
				t.Fatal("unrelated deletion suppressed the visit")
			}
			if err := w.Process(ctx, hour); err != nil {
				t.Fatalf("unrelated hour failed: %v", err)
			}
		})
	}
}

func TestAcquiredFeedDoesNotReplaceNewerUnverifiedBufferWithOldVisit(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	old := chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z"), Hour: 1, Store: [16]byte{1}}
	newer := old
	newer.Hour++
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "The older synthetic page", 512)
	w := newTestWorker()
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, queue: make(chan capturedEvidence, 8), current: &chronicle.Hour{Start: at.Truncate(time.Hour), End: at.Truncate(time.Hour).Add(time.Hour), Generation: &newer, Evidence: []chronicle.Evidence{workerEvidence(at.Truncate(time.Hour))}}}
	defer f.Purge()
	ev, err := chronicle.NewEvidence(o, at, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.accept(capturedEvidence{evidence: ev, at: at, generation: 1, acquired: &old, protected: true})
	hour, ok := f.CurrentHour()
	if !ok || hour.Generation == nil || *hour.Generation != newer || len(hour.Evidence) != 1 {
		t.Fatalf("older visit replaced newer buffer: %+v", hour)
	}
}

func TestAcquiredFeedCombinesUnverifiedEvidenceBeforeDeletionInEitherOrder(t *testing.T) {
	for _, acquiredFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(acquiredFirst), func(t *testing.T) {
			at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
			receipt := chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z")}
			origin := chronicle.AcquisitionReceipt{Generation: receipt, NotBefore: at.Add(-time.Second)}
			a, _ := capture.SanitizeObservation("reader.app", "example.com", "First bounded synthetic page", 512)
			b, _ := capture.SanitizeObservation("reader.app", "example.com", "Second unverified synthetic page", 512)
			w := newTestWorker()
			defer w.Close()
			f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, queue: make(chan capturedEvidence, 8)}
			defer f.Purge()
			addAcquired := func() { f.AddAcquired(a, at, &origin); f.accept(<-f.queue) }
			addUnverified := func() { f.Add(b, at.Add(time.Second)); f.accept(<-f.queue) }
			if acquiredFirst {
				addAcquired()
				addUnverified()
			} else {
				addUnverified()
				addAcquired()
			}
			hour, ok := f.CurrentHour()
			if !ok {
				t.Fatal("hour absent")
			}
			packed, err := chronicle.PackHour(hour)
			if err != nil || len(packed.SourceIDs) != 2 {
				t.Fatalf("mixed sources lost: %+v %v", packed.SourceIDs, err)
			}
		})
	}
}

type gatedUnverifiedFeedRepo struct {
	*feedRepo
	entered, release chan struct{}
	receipt          chronicle.GenerationReceipt
}

func (r *gatedUnverifiedFeedRepo) BeginUnverifiedChronicleGeneration(ctx context.Context, _ time.Time) (chronicle.GenerationReceipt, error) {
	close(r.entered)
	select {
	case <-r.release:
		return r.receipt, nil
	case <-ctx.Done():
		return chronicle.GenerationReceipt{}, ctx.Err()
	}
}
func TestUnverifiedReadCannotJoinNewProtectedHour(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	old := chronicle.GenerationReceipt{HourID: "hour:" + at.Format("20060102T15Z"), Store: [16]byte{1}}
	newer := old
	newer.Hour++
	repo := &gatedUnverifiedFeedRepo{feedRepo: &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 1)}, entered: make(chan struct{}), release: make(chan struct{}), receipt: old}
	w := chronicle.NewWorker(repo, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, queue: make(chan capturedEvidence, 8)}
	defer f.Purge()
	oldSource, _ := capture.SanitizeObservation("reader.app", "example.com", "An old unverified synthetic page", 512)
	fresh, _ := capture.SanitizeObservation("reader.app", "example.com", "A new verified synthetic page", 512)
	f.Add(oldSource, at)
	item := <-f.queue
	done := make(chan struct{})
	go func() { f.accept(item); close(done) }()
	select {
	case <-repo.entered:
	case <-time.After(time.Second):
		t.Fatal("unverified read did not start")
	}
	origin := chronicle.AcquisitionReceipt{Generation: newer, ExplicitHour: 1, NotBefore: at}
	f.AddAcquired(fresh, at.Add(time.Second), &origin)
	f.accept(<-f.queue)
	close(repo.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("unverified read did not finish")
	}
	hour, ok := f.CurrentHour()
	if !ok || len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != fresh.ContentID() || !hour.SourceLimitReached {
		t.Fatalf("stale item joined protected hour: %+v", hour)
	}
}

func TestChronicleFeedOrdersEqualTimestampEvidence(t *testing.T) {
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	a, _ := capture.SanitizeObservation("reader.app", "example.com", "A synthetic page for tie ordering", 512)
	b, _ := capture.SanitizeObservation("reader.app", "example.com", "Another synthetic page for tie ordering", 512)
	if a.ContentID() < b.ContentID() {
		a, b = b, a
	}
	w := newTestWorker()
	defer w.Close()
	f := &chronicleFeed{ctx: context.Background(), worker: w, generation: 1, queue: make(chan capturedEvidence, 8)}
	defer f.Purge()
	f.Add(a, at)
	f.accept(<-f.queue)
	f.Add(b, at)
	f.accept(<-f.queue)
	hour, ok := f.CurrentHour()
	if !ok {
		t.Fatal("hour absent")
	}
	if _, err := chronicle.PackHour(hour); err != nil {
		t.Fatal(err)
	}
	if len(hour.Evidence) != 2 || hour.Evidence[0].SourceID() > hour.Evidence[1].SourceID() {
		t.Fatalf("tie not ordered: %+v", hour.Evidence)
	}
}

type generationOnlyFeedRepo struct{ inner *feedRepo }

func (r generationOnlyFeedRepo) GetChronicle(ctx context.Context, id string) (chronicle.Summary, bool, error) {
	return r.inner.GetChronicle(ctx, id)
}
func (r generationOnlyFeedRepo) PutChronicle(ctx context.Context, s chronicle.Summary) error {
	return r.inner.PutChronicle(ctx, s)
}
func (r generationOnlyFeedRepo) BeginChronicleGeneration(ctx context.Context, id string) (chronicle.GenerationReceipt, error) {
	return r.inner.BeginChronicleGeneration(ctx, id)
}
func (r generationOnlyFeedRepo) PutChronicleGeneration(ctx context.Context, s chronicle.Summary, receipt chronicle.GenerationReceipt) error {
	return r.inner.PutChronicleGeneration(ctx, s, receipt)
}

func TestUnverifiedGenerationProductionWrapperForwardsDeletionPolicy(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	r := sourceVerifiedRepository{inner: s}
	if _, err := r.BeginUnverifiedChronicleGeneration(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChronicle(ctx, "hour:"+start.Format("20060102T15Z")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.BeginUnverifiedChronicleGeneration(ctx, start); !errors.Is(err, chronicle.ErrGenerationSuperseded) {
		t.Fatalf("wrapper allowed deleted hour: %v", err)
	}
	legacy := sourceVerifiedRepository{inner: generationOnlyFeedRepo{inner: &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 1)}}}
	if _, err := legacy.BeginUnverifiedChronicleGeneration(ctx, start); !errors.Is(err, chronicle.ErrWorkerUnavailable) {
		t.Fatalf("wrapper accepted unsupported repository: %v", err)
	}
}
