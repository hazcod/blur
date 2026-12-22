package client

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestLibraryFactPageCannotPublishAfterSourceErasure(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var ids []string
	for i := 0; i < 2; i++ {
		text := fmt.Sprintf("Atlas private fact %d.", i)
		source, err := capture.SanitizeObservation("editor.app", "work.example", text, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutObservationAt(ctx, source, time.Now()); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, source.ContentID())
		chunk := enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("page-fixture"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: source.ContentID()}}}
		if err := store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "editor.app", "work.example")
	first, err := store.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || len(first.Facts) != 1 || !first.HasMore || first.Next == "" {
		t.Fatalf("fixture has no continuation: %+v %v", first, err)
	}
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(store).WithDeletion(deleter)
	t.Cleanup(client.Close)
	app := &libraryRefreshApp{posted: make(chan func(), 4)}
	d := &desktop{app: app, client: client, libraryInspect: &knowledge.Entity{ID: id, Facts: first.Facts, FactsNext: first.Next, FactsHasMore: true}}
	client.NotifyMemoryChanging()
	d.loadMoreInferredFacts(id)
	if d.libraryInspectLoading {
		t.Fatal("fact page started during a memory mutation")
	}
	client.NotifyMemoryStable()
	d.loadMoreInferredFacts(id)
	publishLibraryCallback(t, app)
	if d.libraryInspectLoading || len(d.libraryInspect.Facts) != 2 || d.libraryInspect.Facts[1].Text != "Atlas private fact 1." {
		t.Fatalf("current page did not publish: %+v", d.libraryInspect)
	}
	d.libraryInspect = &knowledge.Entity{ID: id, Facts: first.Facts, FactsNext: first.Next, FactsHasMore: true}
	d.loadMoreInferredFacts(id)
	var publish func()
	select {
	case publish = <-app.posted:
	case <-time.After(5 * time.Second):
		t.Fatal("fact page did not reach the UI queue")
	}
	// Deliberately leave the UI invalidator undelivered: publication itself
	// must not restore source content after deletion changes the epoch.
	if _, err := client.DeleteSource(ids[1]); err != nil {
		t.Fatal(err)
	}
	publish()
	if d.libraryInspect != nil && len(d.libraryInspect.Facts) > 1 {
		t.Fatalf("erased fact was republished: %+v", d.libraryInspect.Facts)
	}
	if d.libraryInspectLoading {
		t.Fatal("stale page left Library inspection loading")
	}
}

func TestNextVisibleInferredFactPageAdvancesEmptyPagesWithinBound(t *testing.T) {
	ctx := context.Background()
	calls := 0
	page, err := nextVisibleInferredFactPage(ctx, "start", func(_ context.Context, after string) (knowledge.FactPage, error) {
		calls++
		if calls < 3 {
			return knowledge.FactPage{HasMore: true, Next: fmt.Sprintf("next-%d", calls)}, nil
		}
		return knowledge.FactPage{Facts: []knowledge.Fact{{ID: "found", Text: "Found"}}}, nil
	})
	if err != nil || calls != 3 || len(page.Facts) != 1 {
		t.Fatal("did not reach the visible fact", calls, page, err)
	}
	calls = 0
	page, err = nextVisibleInferredFactPage(ctx, "start", func(_ context.Context, after string) (knowledge.FactPage, error) {
		calls++
		return knowledge.FactPage{HasMore: true, Next: fmt.Sprintf("next-%d", calls)}, nil
	})
	if err != nil || calls != 4 || page.Next != "next-4" {
		t.Fatal("empty scan was not bounded", calls, page, err)
	}
}
