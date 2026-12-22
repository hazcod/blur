package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
)

type snapshotSearchData struct {
	*libraryInferredReadData
	pages       map[string]enrich.FactSnapshotPage
	progress    map[string]enrich.Progress
	calls       int
	staleAt     string
	staleOnCall int
}

func (d *snapshotSearchData) ListInferredFactSnapshot(_ context.Context, _ string, req enrich.FactSnapshotRequest) (enrich.FactSnapshotPage, error) {
	d.calls++
	if d.staleOnCall > 0 && d.calls == d.staleOnCall {
		return enrich.FactSnapshotPage{}, enrich.ErrStale
	}
	if req.After == d.staleAt && d.staleAt != "" {
		return enrich.FactSnapshotPage{}, enrich.ErrStale
	}
	if req.After != "" && req.Revision != "revision" {
		return enrich.FactSnapshotPage{}, enrich.ErrInvalid
	}
	page := d.pages[req.After]
	if req.Revision != "" && req.After == "" && req.Limit == 1 && len(page.Facts) > 1 {
		page.Facts = page.Facts[:1]
		if !page.HasMore {
			page.HasMore = true
			page.Next = "verify-more"
		}
	}
	return page, nil
}
func (d *snapshotSearchData) GetEnrichmentProgress(_ context.Context, id string) (enrich.Progress, bool, error) {
	p, ok := d.progress[id]
	return p, ok, nil
}
func snapshotSearchFixture(t *testing.T, pages map[string]enrich.FactSnapshotPage, progress map[string]enrich.Progress) (*Client, *snapshotSearchData, knowledge.Entity) {
	t.Helper()
	entity := knowledge.Entity{ID: "auto-" + strings.Repeat("b", 64), Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, FactsHasMore: true, FactsNext: "original-cursor"}
	manual := &libraryReadData{testData: &testData{}, read: func(context.Context, knowledge.PageRequest) (knowledge.Page, error) { return knowledge.Page{}, nil }}
	data := &snapshotSearchData{libraryInferredReadData: &libraryInferredReadData{libraryReadData: manual, readInferred: func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}}, pages: pages, progress: progress}
	c := NewClient(data)
	t.Cleanup(c.Close)
	return c, data, entity
}
func snapshotPage(facts []knowledge.Fact, next string) enrich.FactSnapshotPage {
	return enrich.FactSnapshotPage{FactPage: knowledge.FactPage{Facts: facts, Next: next, HasMore: next != ""}, Revision: "revision"}
}
func TestLibrarySnapshotSearchFindsDeferredFactWithoutChangingCursor(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Kubernetes", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage(nil, "second"), "second": snapshotPage([]knowledge.Fact{fact}, "")}, nil)
	page, err := c.libraryDirectoryPage(context.Background(), "Atlas Kubernetes", knowledge.Project, 0)
	if err != nil || page.total != 1 || page.searchIncomplete || data.calls != 3 || len(page.Entities) != 1 || len(page.Entities[0].Facts) != 0 || page.Entities[0].FactsNext != "second" || len(page.matchingFacts[entity.ID]) != 1 || page.matchingFacts[entity.ID][0].ID != "fact" {
		t.Fatalf("snapshot match: %+v calls=%d err=%v", page, data.calls, err)
	}
	epoch, _ := c.BeginMemoryRead()
	raw, err := c.searchMCPWiki(context.Background(), epoch, mcpWikiParams{Query: "Kubernetes", Limit: 5})
	var response mcpWikiResponse
	if err != nil || json.Unmarshal(raw, &response) != nil || len(response.Entities) != 1 || len(response.Entities[0].MatchingFacts) != 1 || response.Entities[0].FactsNext != "second" || len(response.Entities[0].Facts) != 0 {
		t.Fatalf("MCP preview or cursor: %s %v", raw, err)
	}
}
func TestLibrarySnapshotSearchHonorsCorrectionsAndSuppression(t *testing.T) {
	source := strings.Repeat("a", 64)
	old := knowledge.Fact{ID: "old", Text: "Atlas uses Go", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: source}}}
	correction := knowledge.Fact{ID: "new", Text: "Atlas uses Rust", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: []string{source}}
	c, _, _ := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{old, correction}, "")}, map[string]enrich.Progress{source: {SourceID: source}})
	page, err := c.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("superseded fact matched: %+v %v", page, err)
	}
	page, err = c.libraryDirectoryPage(context.Background(), "Rust", knowledge.Project, 0)
	if err != nil || page.total != 1 || len(page.Entities[0].Facts) != 1 || page.Entities[0].FactsHasMore || page.Entities[0].FactsNext != "" || !page.searchIncomplete || !page.incompleteSubjects[page.Entities[0].ID] {
		t.Fatalf("correction not found: %+v %v", page, err)
	}
	epoch, _ := c.BeginMemoryRead()
	raw, err := c.searchMCPWiki(context.Background(), epoch, mcpWikiParams{Query: "Rust", Limit: 5})
	var response mcpWikiResponse
	if err != nil || json.Unmarshal(raw, &response) != nil || len(response.Entities) != 1 || !response.Entities[0].DetailsTruncated || response.Entities[0].FactsHasMore || !response.Truncated {
		t.Fatalf("missing per-subject authority warning: %s %v", raw, err)
	}
	c2, _, _ := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{old}, "")}, map[string]enrich.Progress{source: {SourceID: source, Suppressed: true}})
	page, err = c2.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("suppressed source treated as authoritative: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchOmitsKnownStaleWindow(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{fact}, "next")}, nil)
	entity.Facts = []knowledge.Fact{fact}
	data.libraryInferredReadData.readInferred = func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}
	data.staleAt = "next"
	page, err := c.libraryDirectoryPage(context.Background(), "Atlas", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("known-stale window published: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchReportsUncheckedOpenLoops(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{fact}, "")}, nil)
	entity.OpenLoops = []knowledge.OpenLoop{{ID: "loop", Text: "Resolve nebula issue", State: knowledge.Proposed, Sources: []knowledge.Source{{UserAuthored: true}}}}
	data.libraryInferredReadData.readInferred = func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}
	page, err := c.libraryDirectoryPage(context.Background(), "nebula", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("unchecked loop gave a complete negative: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchChecksInitiallyMatchingFacts(t *testing.T) {
	source := strings.Repeat("a", 64)
	old := knowledge.Fact{ID: "old", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{ID: source}}}
	correction := knowledge.Fact{ID: "new", Text: "Atlas uses Rust", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: []string{source}}
	c, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{old}, "next"), "next": snapshotPage([]knowledge.Fact{correction}, "")}, nil)
	entity.Facts = []knowledge.Fact{old}
	data.libraryInferredReadData.readInferred = func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}
	page, err := c.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("initial superseded match escaped checking: %+v %v", page, err)
	}
	page, err = c.libraryDirectoryPage(context.Background(), "Atlas", knowledge.Project, 0)
	if err != nil || page.total != 1 || len(page.Entities[0].Facts) != 0 || !page.searchIncomplete {
		t.Fatalf("name search exposed superseded initial fact: %+v %v", page, err)
	}
}
func TestLibrarySnapshotSearchRejectsStaleOrUnboundedPages(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, data, _ := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{fact}, "next")}, nil)
	data.staleAt = "next"
	page, err := c.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("stale snapshot published: %+v %v", page, err)
	}
	page, err = c.libraryDirectoryPage(context.Background(), "Atlas", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("known-stale name result published: %+v %v", page, err)
	}
	data.staleAt = ""
	data.pages["next"] = snapshotPage(nil, "next")
	_, err = c.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if !errors.Is(err, errKnowledgePage) {
		t.Fatalf("repeated cursor accepted: %v", err)
	}
}

func TestLibrarySnapshotSearchRevalidatesAfterSourceChecks(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, data, _ := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{fact}, "")}, nil)
	data.staleOnCall = 2
	page, err := c.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("changed snapshot published: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchFindsRealEncryptedOverflow(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	for batch := 0; batch < 44; batch++ {
		var parts []string
		var proposals []derive.Proposal
		for j := 0; j < 3; j++ {
			text := fmt.Sprintf("Atlas has marker %03d.", batch*3+j)
			if batch == 43 && j == 2 {
				text = "Atlas uses needleterm."
			}
			parts = append(parts, text)
			proposals = append(proposals, derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: text})
		}
		text := strings.Join(parts, " ")
		source, err := capture.SanitizeObservation("chat.app", "work.example", text, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err = store.PutObservationAt(ctx, source, time.Now()); err != nil {
			t.Fatal(err)
		}
		for i := range proposals {
			proposals[i].SourceID = source.ContentID()
		}
		chunk := enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("snapshot-search"), End: len(text), Next: len(text), Complete: true, Proposals: proposals}
		if err = store.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatalf("batch %d: %v", batch, err)
		}
	}
	c := NewClient(store)
	defer c.Close()
	page, err := c.libraryDirectoryPage(ctx, "needleterm", knowledge.Project, 0)
	if err != nil || page.total != 1 || page.searchIncomplete || len(page.Entities) != 1 || len(page.matchingFacts[page.Entities[0].ID]) != 1 || page.matchingFacts[page.Entities[0].ID][0].Text != "Atlas uses needleterm." {
		t.Fatalf("encrypted overflow search: %+v %v", page, err)
	}
	first := page.Entities[0]
	if !first.FactsHasMore || first.FactsNext == "" {
		t.Fatalf("snapshot continuation missing: %+v", first)
	}
	next, err := store.ListInferredFactsPage(ctx, first.ID, knowledge.FactPageRequest{After: first.FactsNext, Limit: 16})
	if err != nil || len(next.Facts) == 0 {
		t.Fatalf("search returned invalid continuation: %+v %v", next, err)
	}
}

func TestLibrarySnapshotSearchCannotPublishAfterMemoryChanges(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, _, _ := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{fact}, "")}, nil)
	app := &libraryRefreshApp{posted: make(chan func(), 4)}
	d := &desktop{app: app, client: c, libraryBrowser: libraryBrowserState{appliedQuery: "Go"}}
	d.loadLibraryBrowserPage(0, false)
	select {
	case publish := <-app.posted:
		c.NotifyMemoryChanging()
		c.NotifyMemoryStable()
		publish()
	case <-time.After(5 * time.Second):
		t.Fatal("search callback did not arrive")
	}
	if len(d.library.Entities) != 0 || len(d.libraryBrowser.matchingFacts) != 0 {
		t.Fatal("search result survived a memory change")
	}
}

func TestLibrarySnapshotSearchOmitsUnfinishedWindow(t *testing.T) {
	pages := map[string]enrich.FactSnapshotPage{}
	for i := 0; i < maxSnapshotSearchPagesPerSubject; i++ {
		after := ""
		if i > 0 {
			after = fmt.Sprintf("page-%d", i)
		}
		pages[after] = snapshotPage(nil, fmt.Sprintf("page-%d", i+1))
	}
	c, _, _ := snapshotSearchFixture(t, pages, nil)
	page, err := c.libraryDirectoryPage(context.Background(), "Atlas", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("unfinished snapshot presented as a subject: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchChecksCompleteEncryptedSubjectAuthority(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	text := "Atlas uses Go. Atlas runs on Linux. Vega uses nebula."
	source, err := capture.SanitizeObservation("chat.app", "work.example", text, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(ctx, source, time.Now()); err != nil {
		t.Fatal(err)
	}
	proposals := []derive.Proposal{
		{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas uses Go.", SourceID: source.ContentID()},
		{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas runs on Linux.", SourceID: source.ContentID()},
		{Kind: knowledge.Project, Name: "Vega", Fact: "Vega uses nebula.", SourceID: source.ContentID()},
	}
	if err := store.ApplyEnrichment(ctx, enrich.Chunk{SourceID: source.ContentID(), ModelKey: enrich.ModelKey("snapshot-authority"), End: len(text), Next: len(text), Complete: true, Proposals: proposals}); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListInferredKnowledge(ctx, enrich.PageRequest{Limit: 10})
	if err != nil || len(page.Entities) != 2 {
		t.Fatalf("fixture: %+v %v", page, err)
	}
	var entity knowledge.Entity
	for _, candidate := range page.Entities {
		if candidate.Name == "Atlas" {
			entity = candidate
		}
	}
	if len(entity.Facts) != 2 || entity.FactsHasMore {
		t.Fatalf("Atlas fixture: %+v", entity)
	}
	var factID string
	for _, fact := range entity.Facts {
		if strings.Contains(fact.Text, "Go") {
			factID = fact.ID
		}
	}
	if factID == "" {
		t.Fatal("missing correction target")
	}
	if err := store.CorrectInferredFact(ctx, entity.ID, factID, "Atlas uses Rust."); err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	result, err := c.libraryDirectoryPage(ctx, "Linux", knowledge.Project, 0)
	if err != nil || result.total != 0 || !result.searchIncomplete {
		t.Fatalf("unchecked suppressed fact matched: %+v %v", result, err)
	}
	result, err = c.libraryDirectoryPage(ctx, "nebula", knowledge.Project, 0)
	if err != nil || result.total != 0 || !result.searchIncomplete {
		t.Fatalf("shared suppressed source treated as authoritative: %+v %v", result, err)
	}
	result, err = c.libraryDirectoryPage(ctx, "Rust", knowledge.Project, 0)
	if err != nil || result.total != 1 || !result.searchIncomplete || !result.incompleteSubjects[entity.ID] || len(result.Entities[0].Facts) != 1 || result.Entities[0].Facts[0].Text != "Atlas uses Rust." {
		t.Fatalf("correction and authority warning: %+v %v", result, err)
	}
}

func TestLibrarySnapshotSearchCompleteWindowRequiresSnapshotSupport(t *testing.T) {
	source := strings.Repeat("a", 64)
	entity := knowledge.Entity{ID: "auto-" + strings.Repeat("b", 64), Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, Facts: []knowledge.Fact{{ID: "old", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{ID: source}}}}}
	manual := &libraryReadData{testData: &testData{}, read: func(context.Context, knowledge.PageRequest) (knowledge.Page, error) { return knowledge.Page{}, nil }}
	data := &libraryInferredReadData{libraryReadData: manual, readInferred: func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}}
	c := NewClient(data)
	defer c.Close()
	page, err := c.libraryDirectoryPage(context.Background(), "Go", knowledge.Project, 0)
	if err != nil || page.total != 0 || !page.searchIncomplete {
		t.Fatalf("unchecked adapter published a complete match: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchDoesNotPreviewNameOnlyMatches(t *testing.T) {
	fact := knowledge.Fact{ID: "fact", Text: "Atlas uses Go", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}
	c, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{fact}, "")}, nil)
	entity.Facts = []knowledge.Fact{fact}
	entity.FactsHasMore = false
	entity.FactsNext = ""
	data.libraryInferredReadData.readInferred = func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}
	page, err := c.libraryDirectoryPage(context.Background(), "Atlas", knowledge.Project, 0)
	if err != nil || page.total != 1 || len(page.matchingFacts[entity.ID]) != 0 {
		t.Fatalf("name match unnecessarily repeated facts: %+v %v", page, err)
	}
}

func TestLibrarySnapshotSearchCompleteWindowShowsMatchBeyondMCPFacts(t *testing.T) {
	var facts []knowledge.Fact
	for i := 0; i < 10; i++ {
		text := fmt.Sprintf("Atlas item %d", i)
		if i == 9 {
			text = "Atlas uses needleterm"
		}
		facts = append(facts, knowledge.Fact{ID: fmt.Sprintf("fact-%d", i), Text: text, State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}})
	}
	c, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage(facts, "")}, nil)
	entity.Facts, entity.FactsHasMore, entity.FactsNext = facts, false, ""
	data.libraryInferredReadData.readInferred = func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}
	epoch, _ := c.BeginMemoryRead()
	raw, err := c.searchMCPWiki(context.Background(), epoch, mcpWikiParams{Query: "needleterm", Limit: 5})
	var response mcpWikiResponse
	if err != nil || json.Unmarshal(raw, &response) != nil || len(response.Entities) != 1 || len(response.Entities[0].Facts) != 6 || len(response.Entities[0].MatchingFacts) != 1 || response.Entities[0].MatchingFacts[0].Text != "Atlas uses needleterm" {
		t.Fatalf("late match lost in MCP: %s %v", raw, err)
	}
}
