package client

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestDocumentCaptureWindowTitleReachesSearchAndAsk(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "title.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	builder, err := capture.NewCaptureBuilder("editor.app", "example.test", strings.Repeat("d", 64), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	defer builder.Abort()
	const title = "Kestrel rollout plan - Editor"
	if err := builder.SetContext(title, "AXTextArea", "Body", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginCapture(ctx, builder.Header()); err != nil {
		t.Fatal(err)
	}
	emit := func(ctx context.Context, parts []capture.CapturePart) error {
		return store.AppendCaptureParts(ctx, builder.Header(), parts)
	}
	if err := builder.Write(ctx, "The rollback owner is Mira.", emit); err != nil {
		t.Fatal(err)
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, emit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PublishCapture(ctx, summary); err != nil {
		t.Fatal(err)
	}
	for range 128 {
		more, err := store.IndexPendingCaptures(ctx, 16)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	client := NewClient(store)
	client.askNow = func() time.Time { return summary.Header().CapturedAt().Add(time.Nanosecond) }
	// "kestrel" occurs only in the window title.
	hits, err := client.SearchMemoryContext(ctx, "kestrel")
	if err != nil || len(hits) != 1 || hits[0].WindowTitle != title {
		t.Fatalf("search hit = %+v err=%v", hits, err)
	}
	retrieval, err := client.RetrievePlan(ctx, assistant.Plan{Kind: assistant.KindLookup, Question: "Kestrel", Terms: []string{"kestrel"}})
	if err != nil || len(retrieval.Evidence) == 0 || retrieval.Evidence[0].Title != title {
		t.Fatalf("ask evidence = %+v err=%v", retrieval.Evidence, err)
	}
}
