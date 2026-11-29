package client

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

type deferredWikiData struct {
	*libraryInferredReadData
	entity knowledge.Entity
}

func (d *deferredWikiData) GetInferredKnowledge(_ context.Context, id string) (knowledge.Entity, bool, error) {
	return d.entity, id == d.entity.ID, nil
}
func (d *deferredWikiData) ListInferredFactsPage(_ context.Context, id string, req knowledge.FactPageRequest) (knowledge.FactPage, error) {
	if id != d.entity.ID || req.After != d.entity.FactsNext {
		return knowledge.FactPage{}, ErrInvalidRequest
	}
	return knowledge.FactPage{Facts: []knowledge.Fact{{ID: "fact", Text: "A current supported fact", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}}}, nil
}

func TestMCPWikiReportsAndContinuesUncheckedFacts(t *testing.T) {
	id := "auto-" + strings.Repeat("a", 64)
	entity := knowledge.Entity{ID: id, Kind: knowledge.Project, Name: "Atlas", State: knowledge.Proposed, FactsHasMore: true, FactsNext: "facts3:" + strings.Repeat("a", 2500)}
	manual := &libraryReadData{testData: &testData{}, read: func(context.Context, knowledge.PageRequest) (knowledge.Page, error) { return knowledge.Page{}, nil }}
	data := &deferredWikiData{libraryInferredReadData: &libraryInferredReadData{libraryReadData: manual, readInferred: func(context.Context, enrich.PageRequest) (knowledge.Page, error) {
		return knowledge.Page{Entities: []knowledge.Entity{entity}}, nil
	}}, entity: entity}
	client := NewClient(data)
	defer client.Close()
	ctx := context.Background()
	epoch, ok := client.BeginMemoryRead()
	if !ok {
		t.Fatal("unstable memory")
	}
	result, err := client.libraryDirectoryPage(ctx, "supported fact", knowledge.Project, 0)
	if err != nil || result.total != 0 || !result.searchIncomplete {
		t.Fatalf("missing incomplete search indication: %+v %v", result, err)
	}
	raw, err := client.searchMCPWiki(ctx, epoch, mcpWikiParams{Query: "supported fact", Limit: 5})
	var search mcpWikiResponse
	if err != nil || json.Unmarshal(raw, &search) != nil || len(search.Entities) != 0 || !search.Truncated {
		t.Fatalf("unchecked search: %s %v", raw, err)
	}
	raw, err = client.searchMCPWiki(ctx, epoch, mcpWikiParams{Query: "Atlas", Limit: 5})
	search = mcpWikiResponse{}
	if err != nil || json.Unmarshal(raw, &search) != nil || len(search.Entities) != 1 || !search.Entities[0].FactsHasMore || search.Entities[0].FactsNext != entity.FactsNext {
		t.Fatalf("subject continuation: %s %v", raw, err)
	}
	raw, err = client.getMCPWikiPage(ctx, epoch, mcpWikiPageParams{ID: id, Limit: 4})
	var first mcpWikiPageResponse
	if err != nil || json.Unmarshal(raw, &first) != nil || !first.FactsHasMore || first.FactsNext != entity.FactsNext {
		t.Fatalf("first page: %s %v", raw, err)
	}
	paramsRaw, _ := json.Marshal(mcpWikiPageParams{ID: id, Limit: 4, FactsAfter: first.FactsNext})
	params, err := decodeMCPWikiPageParams(paramsRaw)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = client.getMCPWikiPage(ctx, epoch, params)
	var next mcpWikiPageResponse
	if err != nil || json.Unmarshal(raw, &next) != nil || len(next.Details) != 1 || next.Details[0].Text != "A current supported fact" || next.FactsHasMore {
		t.Fatalf("continuation page: %s %v", raw, err)
	}
	raw, err = client.listMCPWiki(ctx, epoch, mcpWikiListParams{Limit: 5})
	var list mcpWikiListResponse
	if err != nil || json.Unmarshal(raw, &list) != nil || len(list.Entries) != 1 || !list.Entries[0].FactsHasMore {
		t.Fatalf("list coverage: %s %v", raw, err)
	}
}
