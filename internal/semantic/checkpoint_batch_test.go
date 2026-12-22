package semantic_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/semantic"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type countedSemanticCheckpoints struct {
	*durable.Store
	writes atomic.Int64
	failAt int64
}

var errCheckpointFixture = errors.New("checkpoint fixture failure")

func (s *countedSemanticCheckpoints) PutSemanticCheckpoint(ctx context.Context, checkpoint semantic.Checkpoint) error {
	if s.writes.Add(1) == s.failAt {
		return errCheckpointFixture
	}
	return s.Store.PutSemanticCheckpoint(ctx, checkpoint)
}

func TestSemanticBackfillCheckpointsBoundedSourcePages(t *testing.T) {
	ctx := context.Background()
	store := serviceStore(t)
	for i := 0; i < 9; i++ {
		serviceSource(t, store, "reader.app", fmt.Sprintf("Semantic document number %d has unique content.", i))
	}
	repository := &countedSemanticCheckpoints{Store: store}
	embedder := &serviceEmbedder{}
	worker, err := semantic.NewService(store, repository, embedder, semantic.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if err := worker.Backfill(ctx); err != nil {
		t.Fatal(err)
	}
	if status := worker.Status(); !status.Complete || status.IndexedSources != 9 || embedder.documents.Load() != 9 {
		t.Fatalf("source coverage after backfill: %+v embeddings=%d", status, embedder.documents.Load())
	}
	// Three four-row source pages, the initial and completion fences, and the
	// multipart completion fence are sufficient for nine saved sources.
	if writes := repository.writes.Load(); writes > 6 {
		t.Fatalf("backfill made %d checkpoint commits for three source pages", writes)
	}
}

func TestSemanticPageCheckpointFailureReusesCommittedDocuments(t *testing.T) {
	ctx := context.Background()
	store := serviceStore(t)
	for i := 0; i < 5; i++ {
		serviceSource(t, store, "reader.app", fmt.Sprintf("Checkpoint failure source %d.", i))
	}
	repository := &countedSemanticCheckpoints{Store: store, failAt: 2}
	embedder := &serviceEmbedder{}
	worker, err := semantic.NewService(store, repository, embedder, semantic.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Backfill(ctx); !errors.Is(err, errCheckpointFixture) {
		t.Fatalf("checkpoint failure was hidden: %v", err)
	}
	worker.Close()
	resumedEmbedder := &serviceEmbedder{}
	worker, err = semantic.NewService(store, store, resumedEmbedder, semantic.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if err := worker.Backfill(ctx); err != nil {
		t.Fatal(err)
	}
	if status := worker.Status(); !status.Complete || status.IndexedSources != 5 || resumedEmbedder.documents.Load() != 1 {
		t.Fatalf("checkpoint retry lost or re-embedded documents: %+v calls=%d", status, resumedEmbedder.documents.Load())
	}
}

func TestSemanticPageCheckpointCancellationReusesCommittedDocumentAfterReopen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(testdir.Private(t), "memory.db")
	key := securestore.OfflineFixtureKey()
	store, err := durable.OpenDurable(path, key, durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	serviceSource(t, store, "reader.app", "First retained semantic source.")
	serviceSource(t, store, "reader.app", "Second retained semantic source.")
	embedder := &serviceEmbedder{before: func(_ context.Context, call int32) error {
		if call == 2 {
			cancel()
			return context.Canceled
		}
		return nil
	}}
	worker, err := semantic.NewService(store, store, embedder, semantic.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Backfill(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("backfill interruption: %v", err)
	}
	worker.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, key, durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	resumedEmbedder := &serviceEmbedder{}
	worker, err = semantic.NewService(store, store, resumedEmbedder, semantic.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if err := worker.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := worker.Status(); !status.Complete || status.IndexedSources != 2 || resumedEmbedder.documents.Load() != 1 {
		t.Fatalf("reopen lost or re-embedded committed source: %+v calls=%d", status, resumedEmbedder.documents.Load())
	}
}
