package client

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

const (
	maxSnapshotSearchPagesPerSubject     = 16
	maxSnapshotSearchPages               = 64
	snapshotSearchPageSize               = 16
	maxSnapshotSearchSourceReads         = 256
	maxSnapshotSearchMatches             = 4
	maxCompleteSnapshotSearchPages       = 512
	maxCompleteSnapshotSearchSourceReads = 2048
)

type librarySnapshotSearchBudget struct {
	pages    int
	sources  int
	receipts map[string]librarySnapshotReceipt
}
type librarySnapshotReceipt struct{ found, suppressed bool }

// searchSnapshotFacts collects a complete, revision-fenced subject before it
// judges a match. Its preview is independent of the subject's fact window and
// cursor. The caller must publish under the client memory-mutation fence.
func (c *Client) searchSnapshotFacts(ctx context.Context, entity knowledge.Entity, query string, budget *librarySnapshotSearchBudget) (knowledge.Entity, []knowledge.Fact, bool, bool, error) {
	unchecked := func() (knowledge.Entity, []knowledge.Fact, bool, bool, error) {
		entity.Facts, entity.OpenLoops, entity.ActivitySourceIDs, entity.RelatedIDs = nil, nil, nil, nil
		entity.FactsNext, entity.FactsHasMore = "", false
		return entity, nil, false, true, nil
	}
	reader, ok := c.data.(enrich.FactSnapshotReader)
	if !ok {
		return unchecked()
	}
	repository, ok := c.inferredRepository()
	if !ok || !enrich.IsEntityID(entity.ID) {
		return unchecked()
	}
	var facts []knowledge.Fact
	var first knowledge.FactPage
	seenIDs := map[string]bool{}
	seenCursors := map[string]bool{}
	after, revision := "", ""
	complete := false
	for attempt := 0; attempt < maxSnapshotSearchPagesPerSubject && budget.pages > 0; attempt++ {
		budget.pages--
		pageSize := snapshotSearchPageSize
		if !entity.FactsHasMore {
			pageSize = knowledge.MaxFacts
		}
		page, err := reader.ListInferredFactSnapshot(ctx, entity.ID, enrich.FactSnapshotRequest{After: after, Revision: revision, Limit: pageSize})
		if errors.Is(err, enrich.ErrStale) {
			return unchecked()
		}
		if err != nil {
			return knowledge.Entity{}, nil, false, false, err
		}
		if len(page.Revision) == 0 || len(page.Revision) > 128 || !utf8.ValidString(page.Revision) || strings.ContainsRune(page.Revision, 0) || revision != "" && revision != page.Revision || len(page.Facts) > pageSize || page.HasMore != (page.Next != "") || len(page.Next) > 4096 || !utf8.ValidString(page.Next) || strings.ContainsRune(page.Next, 0) || page.HasMore && (page.Next == after || seenCursors[page.Next]) {
			return knowledge.Entity{}, nil, false, false, errKnowledgePage
		}
		revision = page.Revision
		if attempt == 0 {
			first = page.FactPage
		}
		for _, fact := range page.Facts {
			probe := knowledge.Entity{ID: entity.ID, Kind: entity.Kind, Name: entity.Name, State: entity.State, Facts: []knowledge.Fact{fact}}
			if probe.Validate() != nil || seenIDs[fact.ID] {
				return knowledge.Entity{}, nil, false, false, errKnowledgePage
			}
			seenIDs[fact.ID] = true
			facts = append(facts, fact)
		}
		if !page.HasMore {
			complete = true
			break
		}
		after = page.Next
		seenCursors[after] = true
	}
	if !complete {
		return unchecked()
	}
	superseded := map[string]bool{}
	legacyCorrection := false
	for _, fact := range facts {
		if fact.State == knowledge.Dismissed {
			continue
		}
		authored := false
		for _, source := range fact.Sources {
			authored = authored || source.UserAuthored
		}
		if authored {
			if len(fact.Supersedes) == 0 {
				legacyCorrection = true
			}
			for _, id := range fact.Supersedes {
				superseded[id] = true
			}
		}
	}
	checked := make([]knowledge.Fact, 0, len(facts))
	// Open loops are not part of the fact snapshot contract. Do not claim a
	// complete search when an older adapter supplied such unchecked content.
	incomplete := len(entity.OpenLoops) > 0
	authorityIncomplete := false
	for _, fact := range facts {
		if fact.State == knowledge.Dismissed {
			continue
		}
		sources := make([]knowledge.Source, 0, len(fact.Sources))
		for _, source := range fact.Sources {
			if source.UserAuthored {
				sources = append(sources, source)
				continue
			}
			if superseded[source.ID] {
				// A capture can support multiple unrelated claims. Source-wide
				// supersession alone cannot prove each omitted claim is wrong.
				incomplete = true
				authorityIncomplete = true
				continue
			}
			if legacyCorrection {
				incomplete = true
				authorityIncomplete = true
				continue
			}
			receipt, seen := budget.receipts[source.ID]
			if !seen {
				if budget.sources == 0 {
					incomplete = true
					authorityIncomplete = true
					continue
				}
				budget.sources--
				progress, found, err := repository.GetEnrichmentProgress(ctx, source.ID)
				if err != nil {
					return knowledge.Entity{}, nil, false, false, err
				}
				if found && progress.SourceID != source.ID {
					return knowledge.Entity{}, nil, false, false, errKnowledgePage
				}
				receipt = librarySnapshotReceipt{found: found, suppressed: progress.Suppressed}
				budget.receipts[source.ID] = receipt
			}
			if !receipt.found || receipt.suppressed {
				incomplete = true
				authorityIncomplete = true
				continue
			}
			sources = append(sources, source)
		}
		if len(sources) > 0 {
			fact.Sources = sources
			checked = append(checked, fact)
		}
	}
	// Subject writes can occur while separate source receipts are read. Check
	// the same subject revision again before using the accumulated facts.
	if budget.pages == 0 {
		return unchecked()
	}
	budget.pages--
	verified, err := reader.ListInferredFactSnapshot(ctx, entity.ID, enrich.FactSnapshotRequest{Revision: revision, Limit: 1})
	if errors.Is(err, enrich.ErrStale) {
		return unchecked()
	}
	if err != nil {
		return knowledge.Entity{}, nil, false, false, err
	}
	if verified.Revision != revision || len(verified.Facts) > 1 || verified.HasMore != (verified.Next != "") || len(verified.Next) > 4096 || !utf8.ValidString(verified.Next) || strings.ContainsRune(verified.Next, 0) {
		return knowledge.Entity{}, nil, false, false, errKnowledgePage
	}
	terms := librarySearchTerms(query)
	base := entity
	base.Facts = nil
	base.OpenLoops = nil
	matched := make([]bool, len(terms))
	nameMatched := make([]bool, len(terms))
	for i, term := range terms {
		nameMatched[i] = matchesLibraryEntity(base, term, "")
		matched[i] = nameMatched[i]
	}
	var previews []knowledge.Fact
	for _, fact := range checked {
		useful := false
		for i, term := range terms {
			if libraryTextHasTerm(strings.ToLower(fact.Text), term) {
				matched[i] = true
				useful = useful || !nameMatched[i]
			}
		}
		if useful && len(previews) < maxSnapshotSearchMatches+1 {
			previews = append(previews, fact)
		}
	}
	for _, yes := range matched {
		if !yes {
			return entity, nil, false, incomplete, nil
		}
	}
	// Never mix the preview into Facts. Return the first snapshot window and its
	// own cursor, rather than an older cursor from the directory transaction.
	valid := make(map[string]knowledge.Fact, len(checked))
	validSources := make(map[string]bool)
	for _, fact := range checked {
		valid[fact.ID] = fact
		for _, source := range fact.Sources {
			if source.ID != "" {
				validSources[source.ID] = true
			}
		}
	}
	original := make([]knowledge.Fact, 0, len(first.Facts))
	for _, fact := range first.Facts {
		if checkedFact, ok := valid[fact.ID]; ok {
			original = append(original, checkedFact)
		}
	}
	entity.Facts = original
	entity.FactsNext, entity.FactsHasMore = first.Next, first.HasMore
	if authorityIncomplete {
		// Ordinary continuations do not validate source authority. Do not
		// direct a search caller to details this search had to withhold.
		entity.FactsNext, entity.FactsHasMore = "", false
	}

	var activity []string
	for _, id := range entity.ActivitySourceIDs {
		if validSources[id] {
			activity = append(activity, id)
		} else {
			entity.ActivityHasMore = true
		}
	}
	entity.ActivitySourceIDs, entity.RelatedIDs, entity.OpenLoops = activity, nil, nil
	return entity, previews, true, incomplete, nil
}
