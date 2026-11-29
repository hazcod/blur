package client

import (
	"context"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/search"
)

// Detailed lookups distinguish missing name candidates from details that can
// be checked independently under a revision-fenced subject snapshot.
type inferredKnowledgeDetailedNames interface {
	FindInferredKnowledgeByNamesDetailedInScope(context.Context, []string, int, []string, []string) ([]knowledge.Entity, bool, bool, error)
	FindInferredKnowledgeByNamePartsDetailedInScope(context.Context, []string, int, []string, []string, []knowledge.Kind, []string) ([]knowledge.Entity, bool, bool, error)
}

// recoverIncompleteEntitySummary admits only fully checked Library facts. It
// never upgrades a truncated subject search into a complete authority check.
func (c *Client) recoverIncompleteEntitySummary(ctx context.Context, plan assistant.Plan, terms []string, indexingPending bool) (assistant.DirectAnswer, bool, error) {
	finder, ok := c.data.(inferredKnowledgeDetailedNames)
	if !ok {
		return assistant.DirectAnswer{}, false, nil
	}
	repository, ok := c.inferredRepository()
	if !ok {
		return assistant.DirectAnswer{}, false, nil
	}
	reader, ok := c.data.(enrich.FactSnapshotReader)
	if !ok {
		return assistant.DirectAnswer{}, false, nil
	}
	read, stable := c.beginTopicPublication()
	if !stable {
		return assistant.DirectAnswer{}, false, ErrMemoryChanging
	}
	queries := []string{plan.Entity, search.FoldLower(plan.Entity)}
	entities, missing, _, err := finder.FindInferredKnowledgeByNamesDetailedInScope(ctx, queries, maxTopicKnowledgeCandidates, plan.AppIDs, plan.Domains)
	if err != nil {
		return assistant.DirectAnswer{}, false, err
	}
	if missing || len(entities) >= maxTopicKnowledgeCandidates {
		return assistant.DirectAnswer{}, false, nil
	}
	exclude := make([]string, len(entities))
	for i, entity := range entities {
		exclude[i] = entity.ID
	}
	parts, missing, _, err := finder.FindInferredKnowledgeByNamePartsDetailedInScope(ctx, queries, maxTopicKnowledgeCandidates-len(entities), plan.AppIDs, plan.Domains, nil, exclude)
	if err != nil {
		return assistant.DirectAnswer{}, false, err
	}
	if missing {
		return assistant.DirectAnswer{}, false, nil
	}
	entities = append(entities, parts...)
	authority := newTopicAuthority(repository, reader)
	checked := make([]knowledge.Entity, 0, len(entities))
	incompleteProjection := false
	for _, entity := range entities {
		projected, _, complete, err := authority.project(ctx, entity)
		if err != nil {
			return assistant.DirectAnswer{}, false, err
		}
		if !authority.subjects[entity.ID] || !authority.rejectionKnown[entity.ID] {
			return assistant.DirectAnswer{}, false, nil
		}
		incompleteProjection = incompleteProjection || !complete
		checked = append(checked, projected)
	}
	if incompleteProjection && len(authority.corrected) == 0 {
		return assistant.DirectAnswer{}, false, nil
	}
	// A correction for one matching identity can conflict with a different
	// source's claim. Preserve authored corrections, and label omissions.
	if len(authority.corrected) > 0 {
		for i := range checked {
			var facts []knowledge.Fact
			for _, fact := range checked[i].Facts {
				for _, source := range fact.Sources {
					if source.UserAuthored {
						facts = append(facts, fact)
						break
					}
				}
			}
			checked[i].Facts = facts
		}
	}
	checked, err = c.datedLibraryEntities(ctx, plan, checked)
	if err != nil {
		return assistant.DirectAnswer{}, false, err
	}
	evidence, err := c.inferredEntitiesEvidence(ctx, plan, checked, false)
	if err != nil {
		return assistant.DirectAnswer{}, false, err
	}
	var selected []assistant.Evidence
	for _, item := range evidence {
		item.MatchStart, item.MatchEnd = search.MatchPassage(item.Text, terms, 768)
		if item.MatchEnd > item.MatchStart {
			selected = append(selected, item)
		}
		if len(selected) == 3 {
			break
		}
	}
	if len(selected) == 0 {
		return assistant.DirectAnswer{}, false, nil
	}
	if !read.publish(c, func() {}) {
		return assistant.DirectAnswer{}, false, ErrMemoryChanging
	}
	answer := directEntityEvidenceAnswer(plan, selected, true, indexingPending)
	answer.Publication = &memoryAnswerPublication{client: c, read: read}
	return answer, true, nil
}
