package durable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/search"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// publishTitledCapture publishes text as a document capture whose header
// carries title, and drains the capture indexer.
func publishTitledCapture(t *testing.T, s *Store, app, title, text string, at time.Time) CaptureEdition {
	t.Helper()
	b, err := capture.NewCaptureBuilder(app, "example.test", strings.Repeat("d", 64), at)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Abort()
	if title != "" {
		if err := b.SetContext(title, "AXTextArea", "Body", "Compose"); err != nil {
			t.Fatal(err)
		}
	}
	h := b.Header()
	var parts []capture.CapturePart
	sink := func(_ context.Context, p []capture.CapturePart) error { parts = append(parts, p...); return nil }
	if err := b.Write(context.Background(), text, sink); err != nil {
		t.Fatal(err)
	}
	summary, err := b.Finish(context.Background(), capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	stageStoredCapture(t, s, h, parts)
	edition, err := s.PublishCapture(context.Background(), summary)
	if err != nil {
		t.Fatal(err)
	}
	drainCaptureIndex(t, s)
	return edition
}

// manyTermTitle has more distinct terms than one indexing batch, so the title
// metadata is admitted over several steps.
func manyTermTitle() string {
	words := []string{"dziga"}
	for i := 0; i < 78; i++ {
		words = append(words, string([]byte{'a' + byte(i/26), 'a' + byte(i%26)}))
	}
	return strings.Join(words, " ")
}

func exactScores(t *testing.T, s *Store, term string) map[string]int {
	t.Helper()
	scores := map[string]int{}
	for _, hit := range exactTerm(t, s, term).Hits {
		scores[hit.SourceID] = hit.Score
	}
	return scores
}

func captureRangeIDs(t *testing.T, s *Store, edition CaptureEdition) []string {
	t.Helper()
	var ids []string
	id := edition.Summary.ContentID()
	if err := s.view(context.Background(), func(reader bolt.Reader) error {
		for index := int64(0); index < edition.Summary.PartCount(); index++ {
			head, err := s.captureRangeHead(reader, id, edition.Publication, index)
			if err != nil {
				return err
			}
			for head != "" {
				ids = append(ids, head)
				mapping, _, err := s.captureIndexPartReader(reader, head)
				if err != nil {
					return err
				}
				head = mapping.Next
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestCaptureTitleIsIndexedAndReturnedForPartsAndRanges(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	// The identifier straddles the first part boundary, which makes a range.
	text := strings.Repeat("word ", 6552) + "zulu_yankee_xray_marker " + strings.Repeat("tail ", 400)
	title := manyTermTitle()
	edition := publishTitledCapture(t, s, "com.example.reader", title, text, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	title = edition.Summary.Header().Title()
	id := edition.Summary.ContentID()
	ranges := captureRangeIDs(t, s, edition)
	if edition.Summary.PartCount() < 2 || len(ranges) == 0 {
		t.Fatalf("fixture needs parts and a range: %d %d", edition.Summary.PartCount(), len(ranges))
	}
	sources := append([]string(nil), ranges...)
	for index := int64(0); index < edition.Summary.PartCount(); index++ {
		sources = append(sources, capture.CapturePartSourceID(id, edition.Publication, index))
	}
	scores := exactScores(t, s, "dziga")
	for _, source := range sources {
		evidence, found, err := storage.ReadSourceEvidence(ctx, s, source)
		if err != nil || !found {
			t.Fatal("source unreadable", found, err)
		}
		if evidence.Title() != title || evidence.FocusedName() != "Body" || evidence.FocusedRole() != "AXTextArea" || evidence.FocusedPath() != "Compose" {
			t.Fatalf("context lost: %q %q", evidence.Title(), evidence.FocusedName())
		}
		if scores[source] != 2 {
			t.Fatalf("title-only word score = %d for a source of %d", scores[source], len(sources))
		}
	}
	response, err := search.New(s).Search(ctx, search.Request{Query: "dziga", ResultLimit: 20, SnippetBytes: 64, ResponseBytes: 32768, ScanLimit: 1})
	if err != nil || len(response.Results) == 0 || response.Results[0].Score != 2 {
		t.Fatalf("engine title search: %d results err=%v", len(response.Results), err)
	}
	// The last title term is admitted in a later batch than the first.
	if len(exactScores(t, s, "cz")) != len(sources) {
		t.Fatal("a late title term is missing")
	}
}

func TestCaptureTitleScoresAsAnObservationDoes(t *testing.T) {
	s := openReplicaTestStore(t)
	const title, body = "Cresco - Slack", "cresco quarterly planning"
	observation := titledIndexObservation(t, "slack.app", "example.test", body, title)
	if err := s.PutObservation(context.Background(), observation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IndexPendingExact(context.Background(), 32); err != nil {
		t.Fatal(err)
	}
	edition := publishTitledCapture(t, s, "slack.app", title, body, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	part := capture.CapturePartSourceID(edition.Summary.ContentID(), edition.Publication, 0)
	for _, term := range []string{"cresco", "slack", "quarterly"} {
		scores := exactScores(t, s, term)
		if scores[part] == 0 || scores[part] != scores[observation.ContentID()] {
			t.Fatalf("%q: capture scores %d, observation %d", term, scores[part], scores[observation.ContentID()])
		}
		if _, err := search.New(s).Search(context.Background(), search.Request{Query: term, ResultLimit: 5, SnippetBytes: 64, ResponseBytes: 8192, ScanLimit: 1}); err != nil {
			t.Fatal(term, err)
		}
	}
}

func TestCaptureRepublicationKeepsTheFirstTitle(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	first := publishTitledCapture(t, s, "com.example.reader", "Alpaca draft", "The same document body.", at)
	second := publishTitledCapture(t, s, "com.example.reader", "Walrus draft", "The same document body.", at.Add(time.Minute))
	if first.Summary.ContentID() != second.Summary.ContentID() || second.Summary.Header().Title() != "Alpaca draft" {
		t.Fatalf("second title %q", second.Summary.Header().Title())
	}
	stored, found, err := s.GetCapture(ctx, first.Summary.ContentID())
	if err != nil || !found || stored.Summary.Header().Title() != "Alpaca draft" || stored.Visits != 2 {
		t.Fatal("stored title changed", found, err)
	}
	if len(exactScores(t, s, "alpaca")) != 1 || len(exactScores(t, s, "walrus")) != 0 {
		t.Fatal("index does not follow the first title")
	}
}

func TestCaptureDeletionLeavesNoTitleTerms(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	edition := publishTitledCapture(t, s, "com.example.reader", "Alpaca draft", "A document to delete.", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if len(exactScores(t, s, "alpaca")) != 1 {
		t.Fatal("title not indexed")
	}
	if err := s.DeleteObservationRecord(ctx, edition.Summary.ContentID()); err != nil {
		t.Fatal(err)
	}
	drainCaptureIndex(t, s)
	if scores := exactScores(t, s, "alpaca"); len(scores) != 0 {
		t.Fatal("deleted capture still matches its title", scores)
	}
}

func TestSchema23StoreOpensUnderTitledCapturesWithEmptyTitles(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x9c)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	edition := publishTitledCapture(t, s, "com.example.reader", "", "An untitled document from before.", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	downgradeSchemaStore(t, s, 23, 1024)
	if _, err := openDurableWithHook(path, key, OpenExisting, func() error { return errors.New("sentinel migration failure") }); !errors.Is(err, ErrMigration) {
		t.Fatal("schema 23 did not run an atomic upgrade", err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if OpenSchemaVersion < 24 || s.state.schemaVer != OpenSchemaVersion {
		t.Fatal(fmt.Sprintf("schema = %d", s.state.schemaVer))
	}
	if err := s.readIdentityWithSchemaLimit(ctx, 23); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatal("a schema 23 reader accepted the store", err)
	}
	part := capture.CapturePartSourceID(edition.Summary.ContentID(), edition.Publication, 0)
	evidence, found, err := storage.ReadSourceEvidence(ctx, s, part)
	if err != nil || !found || evidence.Title() != "" || evidence.Text() == "" {
		t.Fatal("old capture unreadable", found, err)
	}
	if _, err := search.New(s).Search(ctx, search.Request{Query: "untitled", ResultLimit: 5, SnippetBytes: 64, ResponseBytes: 8192, ScanLimit: 1}); err != nil {
		t.Fatal(err)
	}
}
