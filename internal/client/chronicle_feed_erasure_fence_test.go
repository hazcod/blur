package client

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/power"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestLiveFeedDoesNotScheduleHourCollectedBeforeRecapErasure(t *testing.T) {
	for _, mode := range []string{"single", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
			o, err := capture.SanitizeObservation("editor.app", "", "Synthetic live-feed evidence.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			id := "hour:" + start.Format("20060102T15Z")
			row := chronicle.Summary{HourID: id, Start: start, End: start.Add(time.Hour), Text: "Synthetic original recap.", SourceIDs: []string{o.ContentID()}}
			if err = putTestChronicle(ctx, s, row); err != nil {
				t.Fatal(err)
			}
			g := &recoveryEvidenceModel{}
			w := chronicle.NewWorker(s, feedPolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			f := newChronicleFeed()
			defer f.Close()
			f.SetWorker(w)
			f.Add(o, start.Add(time.Minute))
			waitCaptureFeed(t, f, 1)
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
			f.closeCurrent(start.Add(time.Hour))
			deadline := time.Now().Add(5 * time.Second)
			for {
				st := w.Status()
				if st.Queued == 0 && st.Running == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("feed did not finish")
				}
				time.Sleep(10 * time.Millisecond)
			}
			_, found, err := s.GetChronicle(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated" {
				if !found || g.calls.Load() != 1 {
					t.Fatal("unrelated deletion discarded live evidence", found, g.calls.Load())
				}
			} else if found || g.calls.Load() != 0 {
				t.Fatal("feed regenerated deleted recap", found, g.calls.Load())
			}
		})
	}
}

type blockingGenerationFeedRepo struct {
	*feedRepo
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingGenerationFeedRepo) BeginChronicleGeneration(ctx context.Context, hour string) (chronicle.GenerationReceipt, error) {
	r.once.Do(func() { close(r.entered); <-r.release })
	return r.feedRepo.BeginChronicleGeneration(ctx, hour)
}

func TestLiveFeedPurgeDoesNotWaitForGenerationReceipt(t *testing.T) {
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	repo := &blockingGenerationFeedRepo{feedRepo: &feedRepo{rows: map[string]chronicle.Summary{}, notify: make(chan struct{}, 1)}, entered: make(chan struct{}), release: make(chan struct{})}
	w := chronicle.NewWorker(repo, feedPolicy{}, feedModel{}, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	f := newChronicleFeed()
	defer f.Close()
	f.SetWorker(w)
	old, _ := capture.SanitizeObservation("editor.app", "", "Synthetic old feed evidence.", 1024)
	newer, _ := capture.SanitizeObservation("editor.app", "", "Synthetic newer feed evidence.", 1024)
	f.Add(old, start.Add(time.Minute))
	select {
	case <-repo.entered:
	case <-time.After(3 * time.Second):
		close(repo.release)
		t.Fatal("receipt not requested")
	}
	purged := make(chan struct{})
	go func() { f.Purge(); close(purged) }()
	select {
	case <-purged:
	case <-time.After(2 * time.Second):
		close(repo.release)
		t.Fatal("purge waited on storage receipt")
	}
	close(repo.release)
	f.Add(newer, start.Add(2*time.Minute))
	h := waitCaptureFeed(t, f, 1)
	if h.Evidence[0].SourceID() != newer.ContentID() {
		t.Fatal("stale evidence survived purge")
	}
}

func (r *blockingGenerationFeedRepo) BeginUnverifiedChronicleGeneration(ctx context.Context, start time.Time) (chronicle.GenerationReceipt, error) {
	return r.BeginChronicleGeneration(ctx, "hour:"+start.UTC().Format("20060102T15Z"))
}
